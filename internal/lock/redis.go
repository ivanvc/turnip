package lock

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

// Records is the whole of what the lock manager knows about Operation
// Records: the key an Operation's id maps to, and how long the record
// written on admission lives. An Operation counts as running only while
// its record exists.
type Records struct {
	Key func(operationID string) string
	TTL time.Duration
}

// RedisLockManager is a LockManager backed by Redis/Valkey.
//
// Redis is one instance, never a cluster, so one script may write both a
// Lock and an Operation Record.
type RedisLockManager struct {
	client  *redis.Client
	records Records
}

// NewRedisLockManager constructs a RedisLockManager using client, writing
// and checking Operation Records as records says.
func NewRedisLockManager(client *redis.Client, records Records) *RedisLockManager {
	return &RedisLockManager{client: client, records: records}
}

var _ LockManager = (*RedisLockManager)(nil)

func lockKey(projectKey string) string {
	return "lock:" + projectKey
}

// maxStateAttempts bounds the compare-and-set loop. A retry happens only
// when another writer moved the same Lock between this one's read and its
// write, which is rare and cannot repeat indefinitely without a competing
// writer also making progress.
const maxStateAttempts = 5

// view is a Lock as one read found it. data is nil when there is no Lock;
// live is its running Operation when that Operation's record exists.
type view struct {
	raw  string
	data *LockData
	live *RunningOperation
}

func (v view) status() LockStatus {
	if v.data == nil {
		return LockStatus{Locked: false}
	}
	return statusOf(*v.data, v.live)
}

func statusOf(d LockData, live *RunningOperation) LockStatus {
	return LockStatus{
		Locked:      true,
		PRNumber:    d.PRNumber,
		LockedAt:    d.LockedAt,
		LockedBy:    d.LockedBy,
		PlanSummary: d.PlanSummary,
		State:       d.DecodedState(),
		Running:     live,

		ReleasePending: d.ReleasePending,
		PlanArgs:       d.PlanArgs,
	}
}

func (m *RedisLockManager) AcquireForPlan(ctx context.Context, projectKey string, prNumber int, lockedBy string, a Admission) (AdmitResult, error) {
	for range maxStateAttempts {
		v, ok, err := m.read(ctx, projectKey)
		if err != nil {
			return AdmitResult{}, err
		}
		if !ok {
			continue
		}

		if v.data == nil {
			running := a.Running
			next := LockData{
				PRNumber: prNumber,
				LockedAt: time.Now(),
				LockedBy: lockedBy,
				State:    StatePlanning,
				Running:  &running,
			}
			written, err := m.compareAndSet(ctx, projectKey, "", &next, &a)
			if err != nil {
				return AdmitResult{}, err
			}
			if written {
				return AdmitResult{Admitted: true, Transition: Transition{To: StatePlanning}}, nil
			}
			// Someone created it between the read and the write. Re-read
			// rather than assume whose it is.
			continue
		}

		if v.data.PRNumber != prNumber {
			return AdmitResult{HeldBy: v.data.PRNumber}, nil
		}
		if v.live != nil {
			return AdmitResult{Running: v.live}, nil
		}

		from := v.data.DecodedState()
		tr, expected := ApplyEvent(from, EventPlanDispatched)
		next := *v.data
		// A combination the table does not expect leaves the state as it
		// is. Otherwise the state is written from the transition, which
		// also gives a Lock written before states existed an explicit one.
		if expected {
			next.State = tr.To
		}
		running := a.Running
		next.Running = &running
		written, err := m.compareAndSet(ctx, projectKey, v.raw, &next, &a)
		if err != nil {
			return AdmitResult{}, err
		}
		if written {
			return AdmitResult{Admitted: true, Transition: tr}, nil
		}
	}

	return AdmitResult{}, fmt.Errorf("lock: acquiring for plan on %q (PR #%d): %w", projectKey, prNumber, ErrLockContended)
}

func (m *RedisLockManager) Snapshot(ctx context.Context, projectKey string) (*Snapshot, error) {
	v, err := m.readSettled(ctx, projectKey)
	if err != nil {
		return nil, err
	}
	if v.data == nil {
		return nil, nil
	}
	return &Snapshot{
		Status:         v.status(),
		Plan:           v.data.planRecord(),
		Running:        v.live,
		ReleasePending: v.data.ReleasePending,
		data:           *v.data,
		raw:            v.raw,
	}, nil
}

func (m *RedisLockManager) AdmitMutating(ctx context.Context, projectKey string, prNumber int, s *Snapshot, a Admission) (AdmitResult, error) {
	// The caller decided from s already; these re-check it so that a
	// caller that skipped a condition cannot admit past it.
	switch {
	case s == nil:
		return AdmitResult{}, nil
	case s.data.PRNumber != prNumber:
		return AdmitResult{HeldBy: s.data.PRNumber}, nil
	case s.Running != nil:
		return AdmitResult{Running: s.Running}, nil
	case s.Status.State != StatePlanReady || s.Plan == nil:
		return AdmitResult{}, nil
	}

	next := s.data
	running := a.Running
	next.Running = &running
	written, err := m.compareAndSet(ctx, projectKey, s.raw, &next, &a)
	if err != nil {
		return AdmitResult{}, err
	}
	if !written {
		return AdmitResult{}, fmt.Errorf("lock: admitting %s on %q (PR #%d): %w", a.Running.Operation, projectKey, prNumber, ErrLockMoved)
	}
	return AdmitResult{Admitted: true}, nil
}

func (m *RedisLockManager) Apply(ctx context.Context, projectKey string, prNumber int, operationID string, ev Event, plan *PlanRecord) (Transition, error) {
	for range maxStateAttempts {
		v, ok, err := m.read(ctx, projectKey)
		if err != nil {
			return Transition{}, err
		}
		if !ok {
			continue
		}
		// An event for a Lock that no longer exists is a no-op, not a
		// failure: an unlock or a pending release may have deleted it, and
		// the Operation's own result still has to reach the reader.
		if v.data == nil {
			return Transition{}, nil
		}
		if v.data.PRNumber != prNumber {
			return Transition{}, fmt.Errorf("lock: applying %q to %q (PR #%d): %w", ev, projectKey, prNumber, ErrLockedByOtherPR)
		}
		if !runs(v.data, operationID) {
			return Transition{}, fmt.Errorf("lock: applying %q from operation %s to %q (PR #%d): %w", ev, operationID, projectKey, prNumber, ErrNotRunningOperation)
		}

		from := v.data.DecodedState()
		var tr Transition
		var next *LockData
		if v.data.ReleasePending {
			// A close is waiting on this Operation: its end releases the
			// Lock, whatever it reports.
			tr = Transition{From: from, Released: true, ByClose: true}
		} else {
			var expected bool
			tr, expected = ApplyEvent(from, ev)
			if !tr.Released {
				n := *v.data
				n.Running = nil
				// Not a combination the table expects: change the state
				// not at all rather than guess, but the Operation has still
				// ended, so it stops running.
				if expected {
					n.State = tr.To
					if plan != nil {
						n.PlanArgs = plan.Args
						n.PlanData = plan.Data
						n.PlanSummary = plan.Summary
						n.PlanUnreported = plan.Unreported
						n.PlanImageDigest = plan.ImageDigest
						n.PlanCommit = plan.Commit
						n.PlanBaseCommit = plan.BaseCommit
					}
				}
				next = &n
			}
		}

		written, err := m.compareAndSet(ctx, projectKey, v.raw, next, nil)
		if err != nil {
			return Transition{}, err
		}
		if written {
			return tr, nil
		}
	}

	return Transition{}, fmt.Errorf("lock: applying %q to %q (PR #%d): %w", ev, projectKey, prNumber, ErrLockContended)
}

func (m *RedisLockManager) EndOperation(ctx context.Context, projectKey string, prNumber int, operationID string) (Transition, error) {
	for range maxStateAttempts {
		v, ok, err := m.read(ctx, projectKey)
		if err != nil {
			return Transition{}, err
		}
		if !ok {
			continue
		}
		if v.data == nil {
			return Transition{}, nil
		}
		if v.data.PRNumber != prNumber {
			return Transition{}, fmt.Errorf("lock: ending operation %s on %q (PR #%d): %w", operationID, projectKey, prNumber, ErrLockedByOtherPR)
		}
		if !runs(v.data, operationID) {
			return Transition{}, fmt.Errorf("lock: ending operation %s on %q (PR #%d): %w", operationID, projectKey, prNumber, ErrNotRunningOperation)
		}

		var tr Transition
		var next *LockData
		if v.data.ReleasePending {
			tr = Transition{From: v.data.DecodedState(), Released: true, ByClose: true}
		} else {
			n := *v.data
			n.Running = nil
			next = &n
		}

		written, err := m.compareAndSet(ctx, projectKey, v.raw, next, nil)
		if err != nil {
			return Transition{}, err
		}
		if written {
			return tr, nil
		}
	}

	return Transition{}, fmt.Errorf("lock: ending operation %s on %q (PR #%d): %w", operationID, projectKey, prNumber, ErrLockContended)
}

func (m *RedisLockManager) Unlock(ctx context.Context, projectKey string, prNumber int) (Transition, *RunningOperation, error) {
	return m.release(ctx, projectKey, prNumber, EventUnlocked)
}

func (m *RedisLockManager) ReleaseOnClose(ctx context.Context, projectKey string, prNumber int) (Transition, *RunningOperation, error) {
	return m.release(ctx, projectKey, prNumber, EventPullRequestClosed)
}

// release deletes prNumber's Lock through the table's ev edge. While an
// Operation runs under it, an unlock writes nothing and a close leaves
// the release pending for that Operation's end; either way the running
// Operation is returned for the caller to name.
func (m *RedisLockManager) release(ctx context.Context, projectKey string, prNumber int, ev Event) (Transition, *RunningOperation, error) {
	for range maxStateAttempts {
		v, ok, err := m.read(ctx, projectKey)
		if err != nil {
			return Transition{}, nil, err
		}
		if !ok {
			continue
		}
		if v.data == nil {
			return Transition{}, nil, nil
		}
		if v.data.PRNumber != prNumber {
			return Transition{}, nil, fmt.Errorf("lock: applying %q to %q (PR #%d): %w", ev, projectKey, prNumber, ErrLockedByOtherPR)
		}

		if v.live != nil {
			if ev != EventPullRequestClosed || v.data.ReleasePending {
				return Transition{}, v.live, nil
			}
			next := *v.data
			next.ReleasePending = true
			written, err := m.compareAndSet(ctx, projectKey, v.raw, &next, nil)
			if err != nil {
				return Transition{}, nil, err
			}
			if written {
				return Transition{}, v.live, nil
			}
			continue
		}

		// Unlock and close release from every state, and take the table's
		// path anyway, so the table stays the whole story.
		tr, _ := ApplyEvent(v.data.DecodedState(), ev)
		if !tr.Released {
			return tr, nil, nil
		}
		written, err := m.compareAndSet(ctx, projectKey, v.raw, nil, nil)
		if err != nil {
			return Transition{}, nil, err
		}
		if written {
			return tr, nil, nil
		}
	}

	return Transition{}, nil, fmt.Errorf("lock: applying %q to %q (PR #%d): %w", ev, projectKey, prNumber, ErrLockContended)
}

// runs reports whether operationID is the Lock's running Operation. Its
// record's existence is not consulted: an Operation whose record expired
// is still the one the Lock names until another is admitted over it.
func runs(d *LockData, operationID string) bool {
	return d.Running != nil && d.Running.ID == operationID
}

func (m *RedisLockManager) GetLockStatus(ctx context.Context, projectKey string) (*LockStatus, error) {
	v, err := m.readSettled(ctx, projectKey)
	if err != nil {
		return nil, err
	}
	status := v.status()
	return &status, nil
}

// listBatchSize is how many keys one SCAN step hints at and how many
// one MGET reads.
const listBatchSize = 100

// globEscaper escapes the characters a Redis MATCH pattern treats as
// special, so a project key prefix is matched literally.
var globEscaper = strings.NewReplacer(`\`, `\\`, "*", `\*`, "?", `\?`, "[", `\[`, "]", `\]`)

// ListLocks scans for lock:<keyPrefix>* and reads the matches in batches.
// A key released between the scan and the read is skipped, as is a
// pending release whose Operation is gone, which is deleted on the way.
func (m *RedisLockManager) ListLocks(ctx context.Context, keyPrefix string) ([]ListedLock, error) {
	pattern := lockKey(globEscaper.Replace(keyPrefix)) + "*"

	seen := map[string]struct{}{}
	var keys []string
	iter := m.client.Scan(ctx, 0, pattern, listBatchSize).Iterator()
	for key := range iter.Vals(ctx) {
		// SCAN may return a key more than once.
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		keys = append(keys, key)
	}
	if err := iter.Err(); err != nil {
		return nil, fmt.Errorf("lock: scanning locks under %q: %w", keyPrefix, err)
	}

	var out []ListedLock
	for start := 0; start < len(keys); start += listBatchSize {
		batch := keys[start:min(start+listBatchSize, len(keys))]
		vals, err := m.client.MGet(ctx, batch...).Result()
		if err != nil {
			return nil, fmt.Errorf("lock: reading locks under %q: %w", keyPrefix, err)
		}
		for i, v := range vals {
			if v == nil {
				continue
			}
			raw, ok := v.(string)
			if !ok {
				return nil, fmt.Errorf("lock: reading %q: unexpected value type %T", batch[i], v)
			}
			projectKey := strings.TrimPrefix(batch[i], "lock:")
			lv, settled, err := m.interpret(ctx, projectKey, raw)
			if err != nil {
				return nil, err
			}
			if !settled {
				if lv, err = m.readSettled(ctx, projectKey); err != nil {
					return nil, err
				}
			}
			// A pending release interpret deleted, or a Lock released
			// since the scan.
			if lv.data == nil {
				continue
			}
			out = append(out, ListedLock{ProjectKey: projectKey, Status: lv.status()})
		}
	}
	return out, nil
}

// read fetches the Lock at projectKey and interprets it. ok is false when
// deleting a pending release found the Lock moved, and the caller should
// read again.
func (m *RedisLockManager) read(ctx context.Context, projectKey string) (view, bool, error) {
	raw, err := m.client.Get(ctx, lockKey(projectKey)).Result()
	if errors.Is(err, redis.Nil) {
		return view{}, true, nil
	}
	if err != nil {
		return view{}, false, fmt.Errorf("lock: reading lock for %q: %w", projectKey, err)
	}
	return m.interpret(ctx, projectKey, raw)
}

// readSettled is read retried until it settles, for a caller with no
// write of its own to loop around.
func (m *RedisLockManager) readSettled(ctx context.Context, projectKey string) (view, error) {
	for range maxStateAttempts {
		v, ok, err := m.read(ctx, projectKey)
		if err != nil {
			return view{}, err
		}
		if ok {
			return v, nil
		}
	}
	return view{}, fmt.Errorf("lock: reading lock for %q: %w", projectKey, ErrLockContended)
}

// interpret decodes raw and checks whether its running Operation is live.
//
// Liveness is the record's existence, checked here rather than inside the
// compare-and-set: records are written only on admission, under a fresh
// id, so one found gone stays gone, and the compare-and-set still guards
// the value whatever this read concluded.
//
// A pending release whose Operation is no longer live is deleted here, by
// whichever reader finds it, as that Operation's end would have; the Lock
// then reads as absent. ok is false when that delete lost to another
// writer.
func (m *RedisLockManager) interpret(ctx context.Context, projectKey, raw string) (view, bool, error) {
	var data LockData
	if err := json.Unmarshal([]byte(raw), &data); err != nil {
		return view{}, false, fmt.Errorf("lock: decoding lock for %q: %w", projectKey, err)
	}

	var live *RunningOperation
	if data.Running != nil {
		n, err := m.client.Exists(ctx, m.records.Key(data.Running.ID)).Result()
		if err != nil {
			return view{}, false, fmt.Errorf("lock: checking operation %s on %q: %w", data.Running.ID, projectKey, err)
		}
		if n > 0 {
			running := *data.Running
			live = &running
		}
	}

	if data.ReleasePending && live == nil {
		written, err := m.compareAndSet(ctx, projectKey, raw, nil, nil)
		if err != nil {
			return view{}, false, err
		}
		return view{}, written, nil
	}

	return view{raw: raw, data: &data, live: live}, true, nil
}

// compareAndSet writes next (nil deletes the Lock) only if the Lock still
// holds raw ("" for absent), and with a, writes its Operation Record in
// the same script. It reports whether it wrote.
func (m *RedisLockManager) compareAndSet(ctx context.Context, projectKey, raw string, next *LockData, a *Admission) (bool, error) {
	var payload []byte
	if next != nil {
		var err error
		payload, err = json.Marshal(next)
		if err != nil {
			return false, fmt.Errorf("lock: marshaling lock data for %q: %w", projectKey, err)
		}
	}

	keys := []string{lockKey(projectKey)}
	args := []any{raw, payload}
	if a != nil {
		if a.Running.ID == "" {
			return false, fmt.Errorf("lock: admitting on %q: the operation has no id", projectKey)
		}
		keys = append(keys, m.records.Key(a.Running.ID))
		args = append(args, a.Record, strconv.FormatInt(m.records.TTL.Milliseconds(), 10))
	}

	res, err := m.client.Eval(ctx, compareAndSetScript, keys, args...).Result()
	if n, _ := res.(int64); err == nil && n == 1 {
		return true, nil
	}
	// A 0 or an error may still mean this write landed: the client retries
	// a command whose reply was lost, and the retry then finds the value
	// its own first run wrote. So the Lock is read once more, and holding
	// exactly what this caller meant to write counts as written: the value
	// names the Operation it admits or ends, so no other writer leaves
	// those bytes. A delete is not read back this way, since a Lock another
	// caller deleted looks the same as one this caller did; a lost reply to
	// a delete reads as a race lost to a deletion, and the caller's re-read
	// finds no Lock.
	if payload != nil {
		if landed, lerr := m.landed(ctx, projectKey, payload); lerr == nil && landed {
			return true, nil
		}
	}
	if err != nil {
		return false, fmt.Errorf("lock: writing lock for %q: %w", projectKey, err)
	}
	return false, nil
}

// landed reports whether the Lock now holds exactly payload.
func (m *RedisLockManager) landed(ctx context.Context, projectKey string, payload []byte) (bool, error) {
	current, err := m.client.Get(ctx, lockKey(projectKey)).Result()
	if errors.Is(err, redis.Nil) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return current == string(payload), nil
}
