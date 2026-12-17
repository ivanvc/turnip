package lock

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The design's Verification rows "Admission", "The whole-value
// compare-and-set", "Events" and "Unlock and close", on miniredis.

// admitApply admits a mutating Operation over a fresh snapshot, failing
// the test unless it is admitted.
func admitApply(t *testing.T, m *RedisLockManager, key string, prNumber int) Admission {
	t.Helper()
	ctx := context.Background()
	s, err := m.Snapshot(ctx, key)
	require.NoError(t, err)
	a := admission("apply")
	a.Running.Commit = testCommit
	res, err := m.AdmitMutating(ctx, key, prNumber, s, a)
	require.NoError(t, err)
	require.True(t, res.Admitted)
	return a
}

func rawLock(t *testing.T, mr *miniredis.Miniredis, key string) string {
	t.Helper()
	raw, err := mr.Get(lockKey(key))
	require.NoError(t, err)
	return raw
}

// beforeScript runs fn just before each compare-and-set script goes out,
// so a test can move the Lock between a reader's read and its write.
type beforeScript struct{ fn func() }

func (h beforeScript) DialHook(next redis.DialHook) redis.DialHook { return next }
func (h beforeScript) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if cmd.Name() == "eval" {
			h.fn()
		}
		return next(ctx, cmd)
	}
}
func (h beforeScript) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}

// once wraps fn so it runs on the first call only.
func once(fn func()) func() {
	var o sync.Once
	return func() { o.Do(fn) }
}

// --- Admission ---

func TestAdmission_TwoPlansRacingForAnAbsentLock(t *testing.T) {
	for _, prs := range [][2]int{{1, 1}, {1, 2}} {
		m, _ := newTestManager(t)
		var wg sync.WaitGroup
		results := make([]AdmitResult, 2)
		for i := range 2 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				res, err := m.AcquireForPlan(context.Background(), pkey, prs[i], "alice", admission("plan"))
				assert.NoError(t, err)
				results[i] = res
			}()
		}
		wg.Wait()

		admitted := 0
		for _, r := range results {
			if r.Admitted {
				admitted++
			} else {
				assert.True(t, r.HeldBy != 0 || r.Running != nil, "the loser is refused with a reason: %+v", r)
			}
		}
		assert.Equal(t, 1, admitted, "PRs %v: exactly one plan is admitted", prs)
	}
}

func TestAdmission_TwoAppliesRacingOverOneLock(t *testing.T) {
	ctx := context.Background()
	m, _ := newTestManager(t)
	planned(t, m, pkey, 1)

	var wg sync.WaitGroup
	var mu sync.Mutex
	admitted, refused := 0, 0
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// The caller's loop: snapshot, admit, snapshot again if moved.
			for range maxStateAttempts {
				s, err := m.Snapshot(ctx, pkey)
				if !assert.NoError(t, err) {
					return
				}
				res, err := m.AdmitMutating(ctx, pkey, 1, s, admission("apply"))
				if err != nil {
					assert.ErrorIs(t, err, ErrLockMoved)
					continue
				}
				mu.Lock()
				if res.Admitted {
					admitted++
				} else {
					assert.NotNil(t, res.Running, "refused as already running")
					refused++
				}
				mu.Unlock()
				return
			}
		}()
	}
	wg.Wait()

	assert.Equal(t, 1, admitted)
	assert.Equal(t, 1, refused)
}

func TestAdmission_LiveRunningOperationRefusesAPlan(t *testing.T) {
	ctx := context.Background()
	m, mr := newTestManager(t)
	first := admission("plan")
	first.Running.Commit = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	_, err := m.AcquireForPlan(ctx, pkey, 1, "auto", first)
	require.NoError(t, err)
	before := rawLock(t, mr, pkey)

	second := admission("plan")
	res, err := m.AcquireForPlan(ctx, pkey, 1, "alice", second)
	require.NoError(t, err)
	assert.False(t, res.Admitted)
	require.NotNil(t, res.Running)
	assert.Equal(t, first.Running, *res.Running)
	assert.Equal(t, first.Running.Commit, res.Running.Commit)

	s, err := m.Snapshot(ctx, pkey)
	require.NoError(t, err)
	require.NotNil(t, s)
	require.NotNil(t, s.Running)
	assert.Equal(t, first.Running.Commit, s.Running.Commit, "a snapshot returns the commit")
	assert.Zero(t, res.HeldBy)
	assert.Equal(t, before, rawLock(t, mr, pkey), "nothing written")
	assert.False(t, mr.Exists(recordKey(second.Running.ID)), "no record for a refused Operation")
}

func TestAdmission_LiveRunningOperationRefusesAMutatingCommand(t *testing.T) {
	ctx := context.Background()
	m, mr := newTestManager(t)
	planned(t, m, pkey, 1)
	first := admitApply(t, m, pkey, 1)
	before := rawLock(t, mr, pkey)

	s, err := m.Snapshot(ctx, pkey)
	require.NoError(t, err)
	require.NotNil(t, s.Running)
	second := admission("apply")
	res, err := m.AdmitMutating(ctx, pkey, 1, s, second)
	require.NoError(t, err)
	assert.False(t, res.Admitted)
	require.NotNil(t, res.Running)
	assert.Equal(t, first.Running, *res.Running)
	assert.Equal(t, testCommit, res.Running.Commit)
	assert.Equal(t, before, rawLock(t, mr, pkey))
	assert.False(t, mr.Exists(recordKey(second.Running.ID)))

	// And a plan is refused the same way while the apply runs.
	pres, err := m.AcquireForPlan(ctx, pkey, 1, "auto", admission("plan"))
	require.NoError(t, err)
	assert.False(t, pres.Admitted)
	require.NotNil(t, pres.Running)
	assert.Equal(t, "apply", pres.Running.Operation)
	status, err := m.GetLockStatus(ctx, pkey)
	require.NoError(t, err)
	assert.Equal(t, StatePlanReady, status.State, "the refused plan superseded nothing")
}

func TestAdmission_RunningOperationWhoseRecordIsGoneAdmits(t *testing.T) {
	ctx := context.Background()

	t.Run("a plan", func(t *testing.T) {
		m, mr := newTestManager(t)
		first := admission("plan")
		_, err := m.AcquireForPlan(ctx, pkey, 1, "auto", first)
		require.NoError(t, err)
		mr.Del(recordKey(first.Running.ID))

		second := admission("plan")
		res, err := m.AcquireForPlan(ctx, pkey, 1, "alice", second)
		require.NoError(t, err)
		assert.True(t, res.Admitted)
		status, err := m.GetLockStatus(ctx, pkey)
		require.NoError(t, err)
		require.NotNil(t, status.Running)
		assert.Equal(t, second.Running.ID, status.Running.ID)
	})

	t.Run("a mutating command", func(t *testing.T) {
		m, mr := newTestManager(t)
		planned(t, m, pkey, 1)
		first := admitApply(t, m, pkey, 1)
		mr.Del(recordKey(first.Running.ID))

		s, err := m.Snapshot(ctx, pkey)
		require.NoError(t, err)
		assert.Nil(t, s.Running, "an Operation whose record expired is not running")
		res, err := m.AdmitMutating(ctx, pkey, 1, s, admission("apply"))
		require.NoError(t, err)
		assert.True(t, res.Admitted)
	})
}

func TestAdmission_WritesTheRecordWithItsTTL(t *testing.T) {
	ctx := context.Background()
	m, mr := newTestManager(t)

	a := admission("plan")
	_, err := m.AcquireForPlan(ctx, pkey, 1, "alice", a)
	require.NoError(t, err)
	got, err := mr.Get(recordKey(a.Running.ID))
	require.NoError(t, err)
	assert.Equal(t, string(a.Record), got)
	assert.Equal(t, testRecordTTL, mr.TTL(recordKey(a.Running.ID)))

	_, err = m.Apply(ctx, pkey, 1, a.Running.ID, EventPlanApplicable, &PlanRecord{Commit: testCommit})
	require.NoError(t, err)
	b := admitApply(t, m, pkey, 1)
	got, err = mr.Get(recordKey(b.Running.ID))
	require.NoError(t, err)
	assert.Equal(t, string(b.Record), got)
	assert.Equal(t, testRecordTTL, mr.TTL(recordKey(b.Running.ID)))
}

func TestAdmitMutating_DefensiveRefusals(t *testing.T) {
	ctx := context.Background()

	t.Run("no Lock", func(t *testing.T) {
		m, _ := newTestManager(t)
		res, err := m.AdmitMutating(ctx, pkey, 1, nil, admission("apply"))
		require.NoError(t, err)
		assert.Equal(t, AdmitResult{}, res)
	})

	t.Run("another pull request's Lock", func(t *testing.T) {
		m, mr := newTestManager(t)
		planned(t, m, pkey, 1)
		s, err := m.Snapshot(ctx, pkey)
		require.NoError(t, err)
		a := admission("apply")
		res, err := m.AdmitMutating(ctx, pkey, 2, s, a)
		require.NoError(t, err)
		assert.False(t, res.Admitted)
		assert.Equal(t, 1, res.HeldBy)
		assert.False(t, mr.Exists(recordKey(a.Running.ID)))
	})

	t.Run("no plan", func(t *testing.T) {
		m, mr := newTestManager(t)
		a := admission("plan")
		_, err := m.AcquireForPlan(ctx, pkey, 1, "alice", a)
		require.NoError(t, err)
		_, err = m.EndOperation(ctx, pkey, 1, a.Running.ID)
		require.NoError(t, err)
		s, err := m.Snapshot(ctx, pkey)
		require.NoError(t, err)
		b := admission("apply")
		res, err := m.AdmitMutating(ctx, pkey, 1, s, b)
		require.NoError(t, err)
		assert.Equal(t, AdmitResult{}, res)
		assert.False(t, mr.Exists(recordKey(b.Running.ID)))
	})
}

// --- The whole-value compare-and-set ---

func TestCompareAndSet_CreationOverAnExistingLockLoses(t *testing.T) {
	ctx := context.Background()
	m, mr := newTestManager(t)

	// PR 2 creates the Lock after PR 1 read it absent.
	holder := `{"pr_number":2,"locked_by":"bob","state":"planning"}`
	m.client.AddHook(beforeScript{fn: once(func() {
		require.NoError(t, mr.Set(lockKey(pkey), holder))
	})})

	a := admission("plan")
	res, err := m.AcquireForPlan(ctx, pkey, 1, "alice", a)
	require.NoError(t, err)
	assert.False(t, res.Admitted, "the creation lost and was decided again")
	assert.Equal(t, 2, res.HeldBy)
	assert.Equal(t, holder, rawLock(t, mr, pkey))
	assert.False(t, mr.Exists(recordKey(a.Running.ID)))
}

func TestCompareAndSet_AChangedValueIsRetriedAndDecidedAgain(t *testing.T) {
	ctx := context.Background()
	m, mr := newTestManager(t)
	planned(t, m, pkey, 1)

	// Another replica admits an apply between this plan's read and write.
	other := admission("apply")
	m.client.AddHook(beforeScript{fn: once(func() {
		s, err := m.Snapshot(ctx, pkey)
		require.NoError(t, err)
		next := s.data
		next.Running = &other.Running
		require.NoError(t, mr.Set(recordKey(other.Running.ID), string(other.Record)))
		require.NoError(t, mr.Set(lockKey(pkey), mustJSON(t, next)))
	})})

	res, err := m.AcquireForPlan(ctx, pkey, 1, "auto", admission("plan"))
	require.NoError(t, err)
	assert.False(t, res.Admitted)
	require.NotNil(t, res.Running, "the retry saw the apply and refused as already running")
	assert.Equal(t, other.Running, *res.Running)
	status, err := m.GetLockStatus(ctx, pkey)
	require.NoError(t, err)
	assert.Equal(t, StatePlanReady, status.State)
}

func TestCompareAndSet_AdmitMutatingOverAMovedLock(t *testing.T) {
	ctx := context.Background()
	m, mr := newTestManager(t)
	planned(t, m, pkey, 1)
	s, err := m.Snapshot(ctx, pkey)
	require.NoError(t, err)

	// A plan dispatched after the snapshot moves the Lock to plan_stale.
	_, err = m.AcquireForPlan(ctx, pkey, 1, "auto", admission("plan"))
	require.NoError(t, err)
	before := rawLock(t, mr, pkey)

	a := admission("apply")
	_, err = m.AdmitMutating(ctx, pkey, 1, s, a)
	require.ErrorIs(t, err, ErrLockMoved)
	assert.Equal(t, before, rawLock(t, mr, pkey))
	assert.False(t, mr.Exists(recordKey(a.Running.ID)), "no record unless admitted")
}

func TestCompareAndSet_GivesUpAfterFiveAttempts(t *testing.T) {
	ctx := context.Background()
	m, mr := newTestManager(t)
	planned(t, m, pkey, 1)

	n := 0
	m.client.AddHook(beforeScript{fn: func() {
		n++
		s, err := m.Snapshot(ctx, pkey)
		require.NoError(t, err)
		next := s.data
		next.LockedBy = "someone-" + string(rune('a'+n))
		require.NoError(t, mr.Set(lockKey(pkey), mustJSON(t, next)))
	}})

	_, err := m.AcquireForPlan(ctx, pkey, 1, "auto", admission("plan"))
	require.ErrorIs(t, err, ErrLockContended)
	assert.Equal(t, maxStateAttempts, n)
}

// --- Events ---

func TestEvents_FromTheRunningOperationClearItWithTheTransition(t *testing.T) {
	ctx := context.Background()
	m, mr := newTestManager(t)
	a := admission("plan")
	_, err := m.AcquireForPlan(ctx, pkey, 1, "alice", a)
	require.NoError(t, err)

	tr, err := m.Apply(ctx, pkey, 1, a.Running.ID, EventPlanApplicable,
		&PlanRecord{Commit: "a1", BaseCommit: "m1", ImageDigest: "sha256:d"})
	require.NoError(t, err)
	assert.Equal(t, Transition{From: StatePlanning, To: StatePlanReady}, tr)

	s, err := m.Snapshot(ctx, pkey)
	require.NoError(t, err)
	assert.Nil(t, s.Running)
	assert.NotContains(t, rawLock(t, mr, pkey), `"running"`)
	require.NotNil(t, s.Plan)
	assert.Equal(t, "a1", s.Plan.Commit)
	assert.Equal(t, "m1", s.Plan.BaseCommit)
}

func TestEvents_FromAnotherOperationChangeNothing(t *testing.T) {
	ctx := context.Background()
	m, mr := newTestManager(t)
	planned(t, m, pkey, 1)

	// Nothing running: a stray result changes nothing.
	before := rawLock(t, mr, pkey)
	_, err := m.Apply(ctx, pkey, 1, "stray", EventMutatingFailed, nil)
	require.ErrorIs(t, err, ErrNotRunningOperation)
	assert.Equal(t, before, rawLock(t, mr, pkey))

	// Another Operation running: still nothing.
	admitApply(t, m, pkey, 1)
	before = rawLock(t, mr, pkey)
	tr, err := m.Apply(ctx, pkey, 1, "stray", EventMutatingSucceeded, nil)
	require.ErrorIs(t, err, ErrNotRunningOperation)
	assert.Equal(t, Transition{}, tr)
	assert.Equal(t, before, rawLock(t, mr, pkey))

	_, err = m.EndOperation(ctx, pkey, 1, "stray")
	require.ErrorIs(t, err, ErrNotRunningOperation)
	assert.Equal(t, before, rawLock(t, mr, pkey))
}

func TestEvents_AnUnexpectedCombinationClearsRunningAndKeepsTheState(t *testing.T) {
	ctx := context.Background()
	m, _ := newTestManager(t)
	planned(t, m, pkey, 1)
	a := admitApply(t, m, pkey, 1)

	tr, err := m.Apply(ctx, pkey, 1, a.Running.ID, EventPlanFailed, nil)
	require.NoError(t, err)
	assert.Equal(t, Transition{From: StatePlanReady, To: StatePlanReady}, tr)

	s, err := m.Snapshot(ctx, pkey)
	require.NoError(t, err)
	assert.Nil(t, s.Running)
	assert.Equal(t, StatePlanReady, s.Status.State)
}

func TestEvents_EndOperationClearsWithoutATransition(t *testing.T) {
	ctx := context.Background()
	m, mr := newTestManager(t)
	planned(t, m, pkey, 1)
	a := admitApply(t, m, pkey, 1)

	tr, err := m.EndOperation(ctx, pkey, 1, a.Running.ID)
	require.NoError(t, err)
	assert.Equal(t, Transition{}, tr)

	s, err := m.Snapshot(ctx, pkey)
	require.NoError(t, err)
	assert.Nil(t, s.Running)
	assert.NotContains(t, rawLock(t, mr, pkey), `"running"`)
	assert.Equal(t, StatePlanReady, s.Status.State)
	assert.NotNil(t, s.Plan, "the plan is still there to apply")

	// No Lock: a no-op.
	tr, err = m.EndOperation(ctx, "owner/repo/none", 1, "op")
	require.NoError(t, err)
	assert.Equal(t, Transition{}, tr)
}

func TestEvents_PendingReleaseDeletesOnTheRunningOperationsEnd(t *testing.T) {
	ctx := context.Background()

	for _, tc := range []struct {
		name string
		end  func(m *RedisLockManager, id string) (Transition, error)
	}{
		{"a failed apply", func(m *RedisLockManager, id string) (Transition, error) {
			return m.Apply(ctx, pkey, 1, id, EventMutatingFailed, nil)
		}},
		{"a succeeded apply", func(m *RedisLockManager, id string) (Transition, error) {
			return m.Apply(ctx, pkey, 1, id, EventMutatingSucceeded, nil)
		}},
		{"a refusal after admission", func(m *RedisLockManager, id string) (Transition, error) {
			return m.EndOperation(ctx, pkey, 1, id)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, _ := newTestManager(t)
			planned(t, m, pkey, 1)
			a := admitApply(t, m, pkey, 1)
			_, running, err := m.ReleaseOnClose(ctx, pkey, 1)
			require.NoError(t, err)
			require.NotNil(t, running)

			tr, err := tc.end(m, a.Running.ID)
			require.NoError(t, err)
			assert.True(t, tr.Released)
			assert.Equal(t, StatePlanReady, tr.From)

			status, err := m.GetLockStatus(ctx, pkey)
			require.NoError(t, err)
			assert.False(t, status.Locked)
		})
	}
}

func TestEvents_PendingReleaseWithADeadOperationIsDeletedByItsReader(t *testing.T) {
	ctx := context.Background()

	setup := func(t *testing.T) (*RedisLockManager, *miniredis.Miniredis) {
		m, mr := newTestManager(t)
		planned(t, m, pkey, 1)
		a := admitApply(t, m, pkey, 1)
		_, _, err := m.ReleaseOnClose(ctx, pkey, 1)
		require.NoError(t, err)
		mr.Del(recordKey(a.Running.ID))
		return m, mr
	}

	t.Run("another pull request's plan", func(t *testing.T) {
		m, _ := setup(t)
		res, err := m.AcquireForPlan(ctx, pkey, 2, "bob", admission("plan"))
		require.NoError(t, err)
		assert.True(t, res.Admitted, "the Lock was released, so #2 takes it")
		assert.Equal(t, Transition{To: StatePlanning}, res.Transition)
	})

	t.Run("a status read", func(t *testing.T) {
		m, mr := setup(t)
		status, err := m.GetLockStatus(ctx, pkey)
		require.NoError(t, err)
		assert.False(t, status.Locked)
		assert.False(t, mr.Exists(lockKey(pkey)))
	})

	t.Run("a snapshot", func(t *testing.T) {
		m, _ := setup(t)
		s, err := m.Snapshot(ctx, pkey)
		require.NoError(t, err)
		assert.Nil(t, s)
	})

	t.Run("a listing", func(t *testing.T) {
		m, mr := setup(t)
		got, err := m.ListLocks(ctx, "owner/repo/")
		require.NoError(t, err)
		assert.Empty(t, got)
		assert.False(t, mr.Exists(lockKey(pkey)))
	})
}

// --- Unlock and close ---

func TestUnlock_RefusedWhileAnOperationRuns(t *testing.T) {
	ctx := context.Background()
	m, mr := newTestManager(t)
	a := admission("plan")
	_, err := m.AcquireForPlan(ctx, pkey, 1, "auto", a)
	require.NoError(t, err)
	before := rawLock(t, mr, pkey)

	tr, running, err := m.Unlock(ctx, pkey, 1)
	require.NoError(t, err)
	assert.Equal(t, Transition{}, tr)
	require.NotNil(t, running)
	assert.Equal(t, a.Running, *running)
	assert.Equal(t, before, rawLock(t, mr, pkey), "nothing written")
}

func TestUnlock_ImmediateWhenNothingRunsOrItsRecordIsGone(t *testing.T) {
	ctx := context.Background()

	t.Run("nothing running", func(t *testing.T) {
		m, mr := newTestManager(t)
		planned(t, m, pkey, 1)
		tr, running, err := m.Unlock(ctx, pkey, 1)
		require.NoError(t, err)
		assert.Nil(t, running)
		assert.Equal(t, Transition{From: StatePlanReady, Released: true}, tr)
		assert.False(t, mr.Exists(lockKey(pkey)))
	})

	t.Run("its record is gone", func(t *testing.T) {
		m, mr := newTestManager(t)
		a := admission("plan")
		_, err := m.AcquireForPlan(ctx, pkey, 1, "auto", a)
		require.NoError(t, err)
		mr.Del(recordKey(a.Running.ID))
		tr, running, err := m.Unlock(ctx, pkey, 1)
		require.NoError(t, err)
		assert.Nil(t, running)
		assert.True(t, tr.Released)
		assert.False(t, mr.Exists(lockKey(pkey)))
	})

	t.Run("no Lock", func(t *testing.T) {
		m, _ := newTestManager(t)
		tr, running, err := m.Unlock(ctx, pkey, 1)
		require.NoError(t, err)
		assert.Nil(t, running)
		assert.Equal(t, Transition{}, tr)
	})

	t.Run("another pull request's Lock", func(t *testing.T) {
		m, mr := newTestManager(t)
		planned(t, m, pkey, 1)
		_, _, err := m.Unlock(ctx, pkey, 2)
		require.ErrorIs(t, err, ErrLockedByOtherPR)
		assert.True(t, mr.Exists(lockKey(pkey)))
	})
}

func TestReleaseOnClose_DeferredWhileAnOperationRuns(t *testing.T) {
	ctx := context.Background()
	m, mr := newTestManager(t)
	planned(t, m, pkey, 1)
	a := admitApply(t, m, pkey, 1)

	tr, running, err := m.ReleaseOnClose(ctx, pkey, 1)
	require.NoError(t, err)
	assert.Equal(t, Transition{}, tr)
	require.NotNil(t, running)
	assert.Equal(t, a.Running, *running)
	assert.Contains(t, rawLock(t, mr, pkey), `"release_pending":true`)

	// The Lock is still #1's: another pull request's plan waits on it.
	res, err := m.AcquireForPlan(ctx, pkey, 2, "bob", admission("plan"))
	require.NoError(t, err)
	assert.False(t, res.Admitted)
	assert.Equal(t, 1, res.HeldBy)

	// A second close changes nothing and names the Operation again.
	before := rawLock(t, mr, pkey)
	_, running, err = m.ReleaseOnClose(ctx, pkey, 1)
	require.NoError(t, err)
	require.NotNil(t, running)
	assert.Equal(t, before, rawLock(t, mr, pkey))

	s, err := m.Snapshot(ctx, pkey)
	require.NoError(t, err)
	assert.True(t, s.ReleasePending)
}

func TestReleaseOnClose_ImmediateWhenNothingRunsOrItsRecordIsGone(t *testing.T) {
	ctx := context.Background()

	t.Run("nothing running", func(t *testing.T) {
		m, mr := newTestManager(t)
		planned(t, m, pkey, 1)
		tr, running, err := m.ReleaseOnClose(ctx, pkey, 1)
		require.NoError(t, err)
		assert.Nil(t, running)
		assert.Equal(t, Transition{From: StatePlanReady, Released: true}, tr)
		assert.False(t, mr.Exists(lockKey(pkey)))
	})

	t.Run("its record is gone", func(t *testing.T) {
		m, mr := newTestManager(t)
		planned(t, m, pkey, 1)
		a := admitApply(t, m, pkey, 1)
		mr.Del(recordKey(a.Running.ID))
		tr, running, err := m.ReleaseOnClose(ctx, pkey, 1)
		require.NoError(t, err)
		assert.Nil(t, running)
		assert.True(t, tr.Released)
		assert.False(t, mr.Exists(lockKey(pkey)))
	})

	t.Run("another pull request's Lock", func(t *testing.T) {
		m, mr := newTestManager(t)
		planned(t, m, pkey, 1)
		_, _, err := m.ReleaseOnClose(ctx, pkey, 2)
		require.ErrorIs(t, err, ErrLockedByOtherPR)
		assert.True(t, mr.Exists(lockKey(pkey)))
	})
}

func TestLockData_StoredRunningWithoutCommitDecodesEmpty(t *testing.T) {
	raw := `{"pr_number":1,"locked_at":"2026-01-01T00:00:00Z","locked_by":"auto","running":{"operation_id":"op-1","operation":"plan"}}`
	var d LockData
	require.NoError(t, json.Unmarshal([]byte(raw), &d))
	require.NotNil(t, d.Running)
	assert.Equal(t, "op-1", d.Running.ID)
	assert.Empty(t, d.Running.Commit)

	out, err := json.Marshal(d.Running)
	require.NoError(t, err)
	assert.NotContains(t, string(out), "commit", "omitted when empty")
}
