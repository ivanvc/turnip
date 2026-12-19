package lock

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The fix-results-after-close design's Decisions 3 and 4: the lock
// manager reports a release the close caused, and the close waiting.

func TestByClose_PlanSucceedsAfterCloseWaited(t *testing.T) {
	ctx := context.Background()
	m, _ := newTestManager(t)
	a := admission("plan")
	_, err := m.AcquireForPlan(ctx, pkey, 1, "alice", a)
	require.NoError(t, err)
	_, running, err := m.ReleaseOnClose(ctx, pkey, 1)
	require.NoError(t, err)
	require.NotNil(t, running)

	tr, err := m.Apply(ctx, pkey, 1, a.Running.ID, EventPlanApplicable, &PlanRecord{Commit: testCommit, ImageDigest: "sha256:d"})
	require.NoError(t, err)
	assert.Equal(t, Transition{From: StatePlanning, Released: true, ByClose: true}, tr)
}

func TestByClose_FailedApplyAfterCloseWaited(t *testing.T) {
	ctx := context.Background()
	m, _ := newTestManager(t)
	planned(t, m, pkey, 1)
	a := admitApply(t, m, pkey, 1)
	_, _, err := m.ReleaseOnClose(ctx, pkey, 1)
	require.NoError(t, err)

	tr, err := m.Apply(ctx, pkey, 1, a.Running.ID, EventMutatingFailed, nil)
	require.NoError(t, err)
	assert.Equal(t, Transition{From: StatePlanReady, Released: true, ByClose: true}, tr)
}

func TestByClose_EndOperationAfterCloseWaited(t *testing.T) {
	ctx := context.Background()
	m, _ := newTestManager(t)
	planned(t, m, pkey, 1)
	a := admitApply(t, m, pkey, 1)
	_, _, err := m.ReleaseOnClose(ctx, pkey, 1)
	require.NoError(t, err)

	tr, err := m.EndOperation(ctx, pkey, 1, a.Running.ID)
	require.NoError(t, err)
	assert.Equal(t, Transition{From: StatePlanReady, Released: true, ByClose: true}, tr)
}

func TestByClose_FalseWithNoCloseWaiting(t *testing.T) {
	ctx := context.Background()

	t.Run("a failed plan from planning", func(t *testing.T) {
		m, _ := newTestManager(t)
		a := admission("plan")
		_, err := m.AcquireForPlan(ctx, pkey, 1, "alice", a)
		require.NoError(t, err)
		tr, err := m.Apply(ctx, pkey, 1, a.Running.ID, EventPlanFailed, nil)
		require.NoError(t, err)
		assert.True(t, tr.Released)
		assert.False(t, tr.ByClose)
	})
	t.Run("a succeeded apply", func(t *testing.T) {
		m, _ := newTestManager(t)
		planned(t, m, pkey, 1)
		a := admitApply(t, m, pkey, 1)
		tr, err := m.Apply(ctx, pkey, 1, a.Running.ID, EventMutatingSucceeded, nil)
		require.NoError(t, err)
		assert.True(t, tr.Released)
		assert.False(t, tr.ByClose)
	})
	t.Run("a failed apply", func(t *testing.T) {
		m, _ := newTestManager(t)
		planned(t, m, pkey, 1)
		a := admitApply(t, m, pkey, 1)
		tr, err := m.Apply(ctx, pkey, 1, a.Running.ID, EventMutatingFailed, nil)
		require.NoError(t, err)
		assert.False(t, tr.ByClose)
	})
	t.Run("an end without a transition", func(t *testing.T) {
		m, _ := newTestManager(t)
		planned(t, m, pkey, 1)
		a := admitApply(t, m, pkey, 1)
		tr, err := m.EndOperation(ctx, pkey, 1, a.Running.ID)
		require.NoError(t, err)
		assert.False(t, tr.Released)
		assert.False(t, tr.ByClose)
	})
}

func TestStatus_ReportsReleasePendingAndPlanArgs(t *testing.T) {
	ctx := context.Background()
	const key = "owner/repo/web"
	m, _ := newTestManager(t)

	a := admission("plan")
	_, err := m.AcquireForPlan(ctx, key, 1, "alice", a)
	require.NoError(t, err)
	_, err = m.Apply(ctx, key, 1, a.Running.ID, EventPlanApplicable,
		&PlanRecord{Commit: testCommit, ImageDigest: "sha256:d", Args: []string{"-target=x"}})
	require.NoError(t, err)

	status, err := m.GetLockStatus(ctx, key)
	require.NoError(t, err)
	assert.False(t, status.ReleasePending)
	assert.Equal(t, []string{"-target=x"}, status.PlanArgs)

	admitApply(t, m, key, 1)
	_, running, err := m.ReleaseOnClose(ctx, key, 1)
	require.NoError(t, err)
	require.NotNil(t, running)

	status, err = m.GetLockStatus(ctx, key)
	require.NoError(t, err)
	assert.True(t, status.ReleasePending)
	assert.Equal(t, []string{"-target=x"}, status.PlanArgs)

	listed, err := m.ListLocks(ctx, "owner/repo/")
	require.NoError(t, err)
	require.Len(t, listed, 1)
	assert.True(t, listed[0].Status.ReleasePending)
	assert.Equal(t, []string{"-target=x"}, listed[0].Status.PlanArgs)
}
