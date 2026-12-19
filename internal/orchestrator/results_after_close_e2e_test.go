package orchestrator

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/turnip-sh/turnip/internal/github"
	"github.com/turnip-sh/turnip/internal/lock"
	"github.com/turnip-sh/turnip/internal/rpc"
)

// Feature: fix-results-after-close, task 5.1. The pilot's sequence on the
// real lock manager: an operation is running when the pull request closes,
// and its result arrives afterwards.

// afterCloseE2EClient is a comment-event client whose pull request can be
// closed mid-test.
type afterCloseE2EClient struct {
	*fakeCommentEventClient
	closed atomic.Bool
}

func (c *afterCloseE2EClient) GetPullRequest(_ context.Context, _, _ string, prNumber int) (*github.PullRequest, error) {
	pr := *c.pr
	pr.Number = prNumber
	pr.Open = !c.closed.Load()
	return &pr, nil
}

func afterCloseE2ESetup(t *testing.T) (*Orchestrator, *lock.RedisLockManager, *afterCloseE2EClient) {
	t.Helper()
	rc := newTestRedisClient(t)
	locks := lock.NewRedisLockManager(rc, testRecords)
	client := &afterCloseE2EClient{fakeCommentEventClient: replicaClient()}
	o := newReplica(t, rc, locks, &fakeJobCreator{t: t}, client)
	return o, locks, client
}

func afterCloseE2EClose(t *testing.T, o *Orchestrator, client *afterCloseE2EClient) {
	t.Helper()
	require.NoError(t, o.handlePRClosed(context.Background(), client, closeEvent()))
	client.closed.Store(true)
}

// afterCloseE2ELastComment waits for a comment beyond the first n posted and
// returns the newest.
func afterCloseE2ELastComment(t *testing.T, client *afterCloseE2EClient, n int) string {
	t.Helper()
	require.Eventually(t, func() bool { return len(client.postedComments()) > n },
		5*time.Second, time.Millisecond, "a comment is posted")
	posted := client.postedComments()
	return posted[len(posted)-1]
}

func afterCloseE2EChanges() rpc.OperationResult {
	return rpc.OperationResult{Success: true, Output: "plan output", Changes: rpc.ChangeSummary{Change: 1}}
}

func TestAfterCloseE2E_DiffFinishesAfterClose(t *testing.T) {
	o, locks, client := afterCloseE2ESetup(t)
	ctx := context.Background()

	require.NoError(t, o.HandleIssueComment(ctx, commentEvent("/turnip diff web", "alice")))
	id := awaitOperation(t, o, "web", "diff")

	afterCloseE2EClose(t, o, client)
	posted := client.postedComments()
	require.Len(t, posted, 1)
	assert.Contains(t, posted[0], "web (released once its running diff finishes)")

	require.NoError(t, o.HandleResult(ctx, id, afterCloseE2EChanges()))

	comment := afterCloseE2ELastComment(t, client, 1)
	assert.Contains(t, comment, closeNote("diff"))
	for _, offer := range []string{"Apply just this project", "Re-plan it", "Release its lock"} {
		assert.NotContains(t, comment, offer)
	}
	assert.True(t, strings.HasSuffix(strings.TrimRight(comment, "\n"), "This pull request is closed and holds no locks."),
		"the comment ends with the closed footer: %q", comment)

	status, err := locks.GetLockStatus(ctx, projectKey("owner", "repo", "web"))
	require.NoError(t, err)
	assert.True(t, status == nil || !status.Locked, "web's Lock is gone")
}

func TestAfterCloseE2E_ApplyStillRunningForAnotherProject(t *testing.T) {
	o, locks, client := afterCloseE2ESetup(t)
	ctx := context.Background()

	// api holds a plan ready to apply, made at the pull request's head.
	apiKey := projectKey("owner", "repo", "api")
	a := testAdmission("diff")
	res, err := locks.AcquireForPlan(ctx, apiKey, 42, "auto", a)
	require.NoError(t, err)
	require.True(t, res.Admitted)
	_, err = locks.Apply(ctx, apiKey, 42, a.Running.ID, lock.EventPlanApplicable, &lock.PlanRecord{
		Data:        []byte("plan-data"),
		ImageDigest: testImageDigest,
		Commit:      openPR().HeadSHA,
	})
	require.NoError(t, err)
	require.NoError(t, o.records.Delete(ctx, a.Running.ID))

	require.NoError(t, o.HandleIssueComment(ctx, commentEvent("/turnip diff web", "alice")))
	diffID := awaitOperation(t, o, "web", "diff")
	require.NoError(t, o.HandleIssueComment(ctx, commentEvent("/turnip apply api", "alice")))
	applyID := awaitOperation(t, o, "api", "apply")

	afterCloseE2EClose(t, o, client)
	posted := client.postedComments()
	require.Len(t, posted, 1)
	assert.Contains(t, posted[0], "web (released once its running diff finishes)")
	assert.Contains(t, posted[0], "api (released once its running apply finishes)")

	require.NoError(t, o.HandleResult(ctx, diffID, afterCloseE2EChanges()))
	comment := afterCloseE2ELastComment(t, client, 1)
	assert.Contains(t, comment, closeNote("diff"))
	assert.True(t, strings.HasSuffix(strings.TrimRight(comment, "\n"),
		"This pull request is closed. Its lock on `api` is released once its running apply finishes."),
		"the diff's comment ends with the waiting sentence: %q", comment)

	require.NoError(t, o.HandleResult(ctx, applyID, rpc.OperationResult{Success: true, Output: "applied", Changes: rpc.ChangeSummary{Change: 1}}))
	comment = afterCloseE2ELastComment(t, client, 2)
	assert.True(t, strings.HasSuffix(strings.TrimRight(comment, "\n"), "This pull request is closed and holds no locks."),
		"the apply's comment ends with the closed footer: %q", comment)

	for _, key := range []string{apiKey, projectKey("owner", "repo", "web")} {
		status, err := locks.GetLockStatus(ctx, key)
		require.NoError(t, err)
		assert.True(t, status == nil || !status.Locked, "%s's Lock is gone", key)
	}
}
