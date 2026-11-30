package orchestrator

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/turnip-sh/turnip/internal/lock"
)

// Feature: fix-concurrent-operations, task 3.2. An unlock keeps the Lock
// of a Project whose Operation runs, and says so; the real lock manager on
// miniredis.

// acquireRunning takes key's Lock for pr with an admission of operation
// and leaves it running. It returns the Operation's id.
func acquireRunning(t *testing.T, locks lock.LockManager, key string, pr int, operation string) string {
	t.Helper()
	a := testAdmission(operation)
	res, err := locks.AcquireForPlan(context.Background(), key, pr, "alice", a)
	require.NoError(t, err)
	require.True(t, res.Admitted)
	return a.Running.ID
}

func unlockRunningSetup(t *testing.T) (*Orchestrator, *lock.RedisLockManager, *fakeCommentEventClient) {
	t.Helper()
	o := testCommentOrchestrator(t, nil)
	locks := lock.NewRedisLockManager(o.redis, testRecords)
	o.locks = locks
	return o, locks, &fakeCommentEventClient{permission: "write", pr: openPR()}
}

func TestUnlock_RefusedWhileAnApplyRuns(t *testing.T) {
	o, locks, client := unlockRunningSetup(t)
	acquireRunning(t, locks, "owner/repo/web", 42, "apply")

	require.NoError(t, callHandleIssueComment(o, client, commentEvent("/turnip unlock web", "alice")))

	posted := client.postedComments()
	require.Len(t, posted, 1)
	assert.Equal(t, "\nNot unlocked (an operation is running, unlock once it finishes):\n- web (apply)\n", posted[0])
	assert.NotEqual(t, "No projects matched this unlock command.", posted[0])
	status, err := locks.GetLockStatus(context.Background(), "owner/repo/web")
	require.NoError(t, err)
	require.NotNil(t, status)
	assert.True(t, status.Locked, "the Lock is kept")
}

func TestUnlock_TakenWhenNothingRuns(t *testing.T) {
	o, locks, client := unlockRunningSetup(t)
	acquireIdle(t, locks, "owner/repo/web", 42, "alice")

	require.NoError(t, callHandleIssueComment(o, client, commentEvent("/turnip unlock web", "alice")))

	posted := client.postedComments()
	require.Len(t, posted, 1)
	assert.Equal(t, "Unlocked:\n- web\n", posted[0])
}

func TestUnlock_TakenWhenTheRunningOperationsRecordIsGone(t *testing.T) {
	o, locks, client := unlockRunningSetup(t)
	id := acquireRunning(t, locks, "owner/repo/web", 42, "apply")
	require.NoError(t, o.records.Delete(context.Background(), id))

	require.NoError(t, callHandleIssueComment(o, client, commentEvent("/turnip unlock web", "alice")))

	posted := client.postedComments()
	require.Len(t, posted, 1)
	assert.Equal(t, "Unlocked:\n- web\n", posted[0])
	status, err := locks.GetLockStatus(context.Background(), "owner/repo/web")
	require.NoError(t, err)
	assert.True(t, status == nil || !status.Locked)
}

func TestUnlock_BareUnlockMixesReleasedAndRunning(t *testing.T) {
	o, locks, client := unlockRunningSetup(t)
	acquireIdle(t, locks, "owner/repo/api", 42, "alice")
	acquireRunning(t, locks, "owner/repo/web", 42, "apply")
	acquireIdle(t, locks, "owner/repo/db", 7, "bob")

	require.NoError(t, callHandleIssueComment(o, client, commentEvent("/turnip unlock", "alice")))

	posted := client.postedComments()
	require.Len(t, posted, 1)
	assert.Equal(t, "Unlocked:\n- api\n\nNot unlocked (an operation is running, unlock once it finishes):\n- web (apply)\n", posted[0])
}
