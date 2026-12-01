package lock

import (
	"context"
	"io"
	"sync"
	"testing"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A write whose reply is lost. The client retries a command after a
// dropped connection, so the script's first run writes and the retry,
// finding that value, returns 0; or the client gives up with an error
// after the script ran. Either way the write landed, and the caller must
// see it as written rather than as a lost race.

// lostReply makes the first compare-and-set script land and then answers
// it as the retry would (0), or with an error when fail is set.
type lostReply struct {
	once sync.Once
	fail bool
}

func (h *lostReply) DialHook(next redis.DialHook) redis.DialHook { return next }
func (h *lostReply) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if cmd.Name() != "eval" {
			return next(ctx, cmd)
		}
		first := false
		h.once.Do(func() { first = true })
		if !first {
			return next(ctx, cmd)
		}
		if err := next(ctx, cmd); err != nil {
			return err
		}
		if h.fail {
			cmd.SetErr(io.EOF)
			return io.EOF
		}
		return next(ctx, cmd) // the retry: the value is already written
	}
}
func (h *lostReply) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}

func TestLostReply_AnAdmittedPlanIsNotRefusedByItself(t *testing.T) {
	for _, fail := range []bool{false, true} {
		ctx := context.Background()
		m, mr := newTestManager(t)
		m.client.AddHook(&lostReply{fail: fail})

		a := admission("plan")
		res, err := m.AcquireForPlan(ctx, pkey, 1, "alice", a)
		require.NoError(t, err)
		assert.True(t, res.Admitted, "fail=%v", fail)
		assert.Nil(t, res.Running)
		assert.Equal(t, a.Running.ID, runningID(ctx, m, pkey))
		assert.True(t, mr.Exists(recordKey(a.Running.ID)))
	}
}

func TestLostReply_AnAdmittedApplyIsNotReportedAsMoved(t *testing.T) {
	ctx := context.Background()
	m, mr := newTestManager(t)
	ok, err := acquireLock(ctx, m, pkey, 1, "", "alice")
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, storePlan(ctx, m, pkey, 1, PlanRecord{ImageDigest: "sha256:abc"}))

	s, err := m.Snapshot(ctx, pkey)
	require.NoError(t, err)
	m.client.AddHook(&lostReply{})
	a := admission("apply")
	res, err := m.AdmitMutating(ctx, pkey, 1, s, a)
	require.NoError(t, err)
	assert.True(t, res.Admitted)
	assert.Equal(t, a.Running.ID, runningID(ctx, m, pkey))
	assert.True(t, mr.Exists(recordKey(a.Running.ID)))
}

func TestLostReply_AnAppliedEventIsReported(t *testing.T) {
	ctx := context.Background()
	m, _ := newTestManager(t)
	a := admission("plan")
	_, err := m.AcquireForPlan(ctx, pkey, 1, "alice", a)
	require.NoError(t, err)

	m.client.AddHook(&lostReply{fail: true})
	tr, err := m.Apply(ctx, pkey, 1, a.Running.ID, EventPlanApplicable, &PlanRecord{Commit: testCommit})
	require.NoError(t, err)
	assert.Equal(t, StatePlanReady, tr.To)
	s, err := m.Snapshot(ctx, pkey)
	require.NoError(t, err)
	assert.Equal(t, StatePlanReady, s.Status.State)
	assert.Nil(t, s.Running)
}

// A delete is not read back (two callers deleting one Lock would both
// see it gone), so a lost reply to one reads as a race lost to a
// deletion: the Lock is gone, and the caller is told nothing was there.
func TestLostReply_AnUnlockStillDeletesTheLock(t *testing.T) {
	ctx := context.Background()
	m, mr := newTestManager(t)
	a := admission("plan")
	_, err := m.AcquireForPlan(ctx, pkey, 1, "alice", a)
	require.NoError(t, err)
	_, err = m.EndOperation(ctx, pkey, 1, a.Running.ID)
	require.NoError(t, err)

	m.client.AddHook(&lostReply{})
	tr, running, err := m.Unlock(ctx, pkey, 1)
	require.NoError(t, err)
	assert.Nil(t, running)
	assert.False(t, tr.Released, "the retry found the Lock already gone")
	assert.False(t, mr.Exists(lockKey(pkey)))
}
