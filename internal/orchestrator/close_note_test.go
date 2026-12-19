package orchestrator

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/turnip-sh/turnip/internal/lock"
	"github.com/turnip-sh/turnip/internal/rpc"
)

func closeNote(operation string) string {
	return "Lock released: the pull request was closed while this " + operation + " ran. This project is free for another pull request to plan against."
}

// closeWhileRunning closes testPR while its Operation runs, which leaves the
// release waiting for that Operation's end.
func closeWhileRunning(t *testing.T, o *Orchestrator) {
	t.Helper()
	tr, running, err := o.locks.ReleaseOnClose(context.Background(), sitesKey, testPR.Number)
	require.NoError(t, err)
	require.NotNil(t, running, "an Operation runs under the Lock")
	assert.False(t, tr.Released, "the release waits for the Operation")
}

func TestCloseNote_SuccessfulPlanResult(t *testing.T) {
	o, locks, client := concurrentOrchestrator(t, &fakeJobCreator{t: t})
	ctx := context.Background()
	require.Nil(t, o.dispatchOnly(ctx, client, testRepo, testPR, testHelmfileTarget()))
	id := awaitOperation(t, o, "helm-a", "diff")
	closeWhileRunning(t, o)

	r := finalizedResult(t, o, id, func() {
		require.NoError(t, o.HandleResult(ctx, id, rpc.OperationResult{Success: true, Output: "plan output"}))
	})

	assert.Equal(t, closeNote("diff"), r.LockNote)
	assert.True(t, r.LockReleased)
	assert.False(t, r.Locked)
	status, err := locks.GetLockStatus(ctx, sitesKey)
	require.NoError(t, err)
	assert.False(t, status.Locked, "the Lock is gone")
}

func TestCloseNote_FailedApplyResult(t *testing.T) {
	o, _, client := concurrentOrchestrator(t, &fakeJobCreator{t: t})
	seedPlanReady(t, o)
	ctx := context.Background()
	require.Nil(t, o.dispatchOnly(ctx, client, testRepo, testPR, applyTarget()))
	id := awaitOperation(t, o, "helm-a", "apply")
	closeWhileRunning(t, o)

	r := finalizedResult(t, o, id, func() {
		require.NoError(t, o.HandleResult(ctx, id, rpc.OperationResult{Success: false, Output: "apply failed"}))
	})

	assert.Equal(t, closeNote("apply"), r.LockNote)
	assert.True(t, r.LockReleased)
	assert.False(t, r.Locked)
}

func TestCloseNote_StartTimeoutSweep(t *testing.T) {
	o, _, client := concurrentOrchestrator(t, &fakeJobCreator{t: t})
	ctx := context.Background()
	require.Nil(t, o.dispatchOnly(ctx, client, testRepo, testPR, testHelmfileTarget()))
	id := awaitOperation(t, o, "helm-a", "diff")
	closeWhileRunning(t, o)
	require.NoError(t, o.records.mutate(ctx, id, func(rec *OperationRecord) {
		rec.StartDeadline = time.Now().Add(-time.Minute).Unix()
	}))

	r := publishedSweep(t, o, id)

	assert.Equal(t, closeNote("diff"), r.LockNote)
	assert.True(t, r.LockReleased)
	assert.False(t, r.Locked)
}

// A release no close waited for keeps its event's own note.
func TestCloseNote_ReleaseWithoutACloseKeepsTheEventsNote(t *testing.T) {
	o, _, client := concurrentOrchestrator(t, &fakeJobCreator{t: t})
	ctx := context.Background()
	require.Nil(t, o.dispatchOnly(ctx, client, testRepo, testPR, testHelmfileTarget()))
	id := awaitOperation(t, o, "helm-a", "diff")

	r := finalizedResult(t, o, id, func() {
		require.NoError(t, o.HandleResult(ctx, id, rpc.OperationResult{Success: false, Output: "plan failed"}))
	})

	assert.Equal(t, "Lock released: the plan failed, so nothing was recorded. This project is free for another pull request to plan against.", r.LockNote)
	assert.True(t, r.LockReleased)
}

func TestLockNoteFor_CloseNamesTheOperationAheadOfTheEvent(t *testing.T) {
	tr := lock.Transition{Released: true, ByClose: true}
	assert.Equal(t, closeNote("sync"), lockNoteFor(lock.EventPlanFailed, tr, "sync"))
	assert.Empty(t, lockNoteFor(lock.EventPullRequestClosed, lock.Transition{Released: true}, "sync"), "no generic note")
}
