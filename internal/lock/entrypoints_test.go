package lock

import (
	"context"
	"os"
	"sync"
	"testing"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const pkey = "owner/repo/project"

// planned acquires pkey for prNumber and reports a successful plan from
// that Operation, leaving the Lock plan_ready with a plan and nothing
// running.
func planned(t *testing.T, m *RedisLockManager, key string, prNumber int) {
	t.Helper()
	ctx := context.Background()
	a := admission("plan")
	res, err := m.AcquireForPlan(ctx, key, prNumber, "alice", a)
	require.NoError(t, err)
	require.True(t, res.Admitted)
	_, err = m.Apply(ctx, key, prNumber, a.Running.ID, EventPlanApplicable, &PlanRecord{Commit: testCommit, ImageDigest: "sha256:d"})
	require.NoError(t, err)
}

func TestAcquireForPlan_CreatesInPlanning(t *testing.T) {
	ctx := context.Background()
	m, _ := newTestManager(t)

	a := admission("plan")
	res, err := m.AcquireForPlan(ctx, pkey, 1, "alice", a)
	require.NoError(t, err)
	require.True(t, res.Admitted)
	assert.Equal(t, StatePlanning, res.Transition.To)
	assert.False(t, res.Transition.Released)

	status, err := m.GetLockStatus(ctx, pkey)
	require.NoError(t, err)
	assert.Equal(t, StatePlanning, status.State)
	require.NotNil(t, status.Running)
	assert.Equal(t, a.Running, *status.Running)
}

// The edge the slice exists for: dispatching a plan supersedes the stored
// one at the dispatch, not minutes later when the Runner reports.
func TestAcquireForPlan_SupersedesAStoredPlan(t *testing.T) {
	ctx := context.Background()
	m, _ := newTestManager(t)
	planned(t, m, pkey, 1)
	require.NotNil(t, getPlan(t, m, pkey))

	res, err := m.AcquireForPlan(ctx, pkey, 1, "alice", admission("plan"))
	require.NoError(t, err)
	require.True(t, res.Admitted)
	assert.Equal(t, StatePlanReady, res.Transition.From)
	assert.Equal(t, StatePlanStale, res.Transition.To, "a new plan invalidates the stored one")

	status, err := m.GetLockStatus(ctx, pkey)
	require.NoError(t, err)
	assert.Equal(t, StatePlanStale, status.State)
	assert.Nil(t, getPlan(t, m, pkey), "the recorded plan is no longer available to an apply")
}

func TestAcquireForPlan_DifferentPRChangesNothing(t *testing.T) {
	ctx := context.Background()
	m, mr := newTestManager(t)
	planned(t, m, pkey, 1)
	before, err := mr.Get(lockKey(pkey))
	require.NoError(t, err)

	a := admission("plan")
	res, err := m.AcquireForPlan(ctx, pkey, 2, "bob", a)
	require.NoError(t, err)
	assert.False(t, res.Admitted)
	assert.Equal(t, 1, res.HeldBy)
	assert.Nil(t, res.Running)

	after, err := mr.Get(lockKey(pkey))
	require.NoError(t, err)
	assert.Equal(t, before, after, "a refused acquire must not move the holder's Lock")
	assert.False(t, mr.Exists(recordKey(a.Running.ID)), "nor write a record")
}

// A Lock written before states existed decodes as stale; dispatching a
// plan is where it gains an explicit state rather than decoding forever.
func TestAcquireForPlan_UpgradesALegacyLock(t *testing.T) {
	ctx := context.Background()
	m, mr := newTestManager(t)

	legacy := `{"pr_number":1,"pull_request_url":"u","locked_by":"alice","has_plan":true}`
	require.NoError(t, mr.Set(lockKey(pkey), legacy))

	res, err := m.AcquireForPlan(ctx, pkey, 1, "alice", admission("plan"))
	require.NoError(t, err)
	require.True(t, res.Admitted)
	assert.Equal(t, StatePlanStale, res.Transition.From)
	assert.Equal(t, StatePlanStale, res.Transition.To)

	raw, err := mr.Get(lockKey(pkey))
	require.NoError(t, err)
	assert.Contains(t, raw, `"state":"plan_stale"`, "the state is now written explicitly")
	assert.NotContains(t, raw, "pull_request_url", "the URL is dropped at the next write")
}

func TestApply_RecordsThePlanAndMovesToPlanReady(t *testing.T) {
	ctx := context.Background()
	m, _ := newTestManager(t)
	a := admission("plan")
	_, err := m.AcquireForPlan(ctx, pkey, 1, "alice", a)
	require.NoError(t, err)

	tr, err := m.Apply(ctx, pkey, 1, a.Running.ID, EventPlanApplicable,
		&PlanRecord{Args: []string{"-l", "name=web"}, Commit: "a1", BaseCommit: "m1"})
	require.NoError(t, err)
	assert.Equal(t, StatePlanReady, tr.To)

	plan := getPlan(t, m, pkey)
	require.NotNil(t, plan)
	assert.Equal(t, []string{"-l", "name=web"}, plan.Args)
	assert.Equal(t, "a1", plan.Commit)
	assert.Equal(t, "m1", plan.BaseCommit)
}

func TestApply_ReleaseAndHoldDependOnWhatWasEstablished(t *testing.T) {
	ctx := context.Background()

	t.Run("a failed plan with nothing established releases", func(t *testing.T) {
		m, _ := newTestManager(t)
		a := admission("plan")
		_, err := m.AcquireForPlan(ctx, pkey, 1, "alice", a)
		require.NoError(t, err)

		tr, err := m.Apply(ctx, pkey, 1, a.Running.ID, EventPlanFailed, nil)
		require.NoError(t, err)
		assert.True(t, tr.Released)

		status, err := m.GetLockStatus(ctx, pkey)
		require.NoError(t, err)
		assert.False(t, status.Locked)
	})

	t.Run("a failed plan after one succeeded keeps the Lock", func(t *testing.T) {
		m, _ := newTestManager(t)
		planned(t, m, pkey, 1)
		a := admission("plan") // the push
		_, err := m.AcquireForPlan(ctx, pkey, 1, "alice", a)
		require.NoError(t, err)

		tr, err := m.Apply(ctx, pkey, 1, a.Running.ID, EventPlanFailed, nil)
		require.NoError(t, err)
		assert.False(t, tr.Released, "a typo must not evict an author who had a working plan")
		assert.Equal(t, StatePlanStale, tr.To)

		status, err := m.GetLockStatus(ctx, pkey)
		require.NoError(t, err)
		assert.True(t, status.Locked)
	})
}

// Closing a pull request with nothing running deletes the Lock, and a
// late result still has to reach the reader.
func TestApply_MissingLockIsANoOpNotAnError(t *testing.T) {
	ctx := context.Background()
	m, _ := newTestManager(t)

	tr, err := m.Apply(ctx, pkey, 1, "op", EventMutatingSucceeded, nil)
	require.NoError(t, err, "a vanished Lock is an expected race, not a failure")
	assert.False(t, tr.Released)
	assert.Empty(t, tr.From)
}

func TestApply_OtherPRsLockIsAnError(t *testing.T) {
	ctx := context.Background()
	m, _ := newTestManager(t)
	a := admission("plan")
	_, err := m.AcquireForPlan(ctx, pkey, 1, "alice", a)
	require.NoError(t, err)

	_, err = m.Apply(ctx, pkey, 2, a.Running.ID, EventMutatingSucceeded, nil)
	assert.ErrorIs(t, err, ErrLockedByOtherPR)
}

// realAddr skips rather than fails, so a plain `go test ./...` needs no
// infrastructure. miniredis serializes every command, so it cannot fail
// the way a real instance would, which is the whole point of this file's
// last two tests.
func realAddr(t *testing.T) string {
	t.Helper()
	addr := os.Getenv("TURNIP_TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("TURNIP_TEST_REDIS_ADDR not set; skipping real-Redis atomicity test")
	}
	return addr
}

func realManager(t *testing.T, key string) *RedisLockManager {
	t.Helper()
	client := redis.NewClient(&redis.Options{Addr: realAddr(t)})
	t.Cleanup(func() {
		_ = client.Del(context.Background(), lockKey(key)).Err()
		_ = client.Close()
	})
	require.NoError(t, client.Del(context.Background(), lockKey(key)).Err())
	return NewRedisLockManager(client, testRecords())
}

// Exactly one concurrent release wins. Everything else must see the Lock
// already gone and report no transition, never a second release.
func TestApply_ConcurrentReleaseHasOneWinner(t *testing.T) {
	ctx := context.Background()
	key := pkey + "/concurrent-release"
	m := realManager(t, key)

	planned(t, m, key, 1)
	a := admission("apply")
	s, err := m.Snapshot(ctx, key)
	require.NoError(t, err)
	res, err := m.AdmitMutating(ctx, key, 1, s, a)
	require.NoError(t, err)
	require.True(t, res.Admitted)

	const n = 12
	var wg sync.WaitGroup
	var mu sync.Mutex
	released := 0
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tr, err := m.Apply(ctx, key, 1, a.Running.ID, EventMutatingSucceeded, nil)
			assert.NoError(t, err)
			mu.Lock()
			defer mu.Unlock()
			if tr.Released {
				released++
			}
		}()
	}
	wg.Wait()

	assert.Equal(t, 1, released, "exactly one caller may release a Lock")
}

// Concurrent dispatches against a PlanReady Lock: exactly one is
// admitted, and only it observes the PlanReady-to-PlanStale edge; the
// rest are refused as already running.
func TestAcquireForPlan_ConcurrentDispatchSupersedesOnce(t *testing.T) {
	ctx := context.Background()
	key := pkey + "/concurrent-dispatch"
	m := realManager(t, key)

	planned(t, m, key, 1)

	const n = 12
	var wg sync.WaitGroup
	var mu sync.Mutex
	superseded, admitted := 0, 0
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := m.AcquireForPlan(ctx, key, 1, "alice", admission("plan"))
			assert.NoError(t, err)
			mu.Lock()
			defer mu.Unlock()
			if res.Admitted {
				admitted++
			}
			if res.Transition.From == StatePlanReady && res.Transition.To == StatePlanStale {
				superseded++
			}
		}()
	}
	wg.Wait()

	assert.Equal(t, 1, admitted, "only one plan may run")
	assert.Equal(t, 1, superseded, "only one dispatch may supersede the stored plan")

	status, err := m.GetLockStatus(ctx, key)
	require.NoError(t, err)
	assert.Equal(t, StatePlanStale, status.State)
}
