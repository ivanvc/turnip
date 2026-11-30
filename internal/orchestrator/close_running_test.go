package orchestrator

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/turnip-sh/turnip/internal/github"
	"github.com/turnip-sh/turnip/internal/lock"
	"github.com/turnip-sh/turnip/internal/rpc"
)

// Feature: fix-concurrent-operations, task 3.2. Closing a pull request
// during an apply defers the Lock's release to the Operation's end.

func closeEvent() *github.WebhookEvent {
	return &github.WebhookEvent{
		Action:       "closed",
		Repository:   github.Repository{Owner: "owner", Name: "repo"},
		PullRequest:  &github.PullRequest{Number: testPR.Number, HeadSHA: testPR.HeadSHA, HeadRepo: github.Repository{Owner: "owner", Name: "repo"}},
		Installation: github.Installation{ID: 1},
	}
}

// startApplyAndClose leaves testPR's apply for helm-a running and the pull
// request closed, and returns the apply's Operation id.
func startApplyAndClose(t *testing.T, o *Orchestrator, client *sitesClient) (string, *fakePRClient) {
	t.Helper()
	ctx := context.Background()
	seedPlanReady(t, o)
	require.Nil(t, o.dispatchOnly(ctx, client, testRepo, testPR, applyTarget()))
	id := awaitOperation(t, o, "helm-a", "apply")

	prClient := &fakePRClient{files: map[string][]byte{"turnip.yaml": []byte(validTurnipYAML)}}
	require.NoError(t, o.handlePRClosed(ctx, prClient, closeEvent()))
	return id, prClient
}

func requireReleased(t *testing.T, locks lock.LockManager) {
	t.Helper()
	status, err := locks.GetLockStatus(context.Background(), sitesKey)
	require.NoError(t, err)
	assert.True(t, status == nil || !status.Locked, "the Lock is released")
}

func TestClose_DuringAnApplyHoldsTheLockUntilItEnds(t *testing.T) {
	for _, tc := range []struct {
		name   string
		result rpc.OperationResult
	}{
		{name: "success", result: rpc.OperationResult{Success: true, Output: "applied"}},
		{name: "failure", result: rpc.OperationResult{Success: false, Output: "apply failed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			o, locks, client := concurrentOrchestrator(t, &fakeJobCreator{t: t})
			id, prClient := startApplyAndClose(t, o, client)

			posted := prClient.postedComments()
			require.Len(t, posted, 1)
			assert.Equal(t, "Unlocked the following projects since this PR closed:\n- helm-a (released once its running apply finishes)\n", posted[0])

			status := lockStatus(t, locks)
			assert.True(t, status.Locked, "the Lock is still held")
			assert.Equal(t, testPR.Number, status.PRNumber)

			// Another pull request's plan waits on it as a lock wait.
			res, err := locks.AcquireForPlan(ctx, sitesKey, 99, "bob", testAdmission("diff"))
			require.NoError(t, err)
			assert.False(t, res.Admitted, "the plan waits on the held Lock")

			finalizedResult(t, o, id, func() {
				require.NoError(t, o.HandleResult(ctx, id, tc.result))
			})
			requireReleased(t, locks)
		})
	}
}

func TestClose_NothingToListPostsNoComment(t *testing.T) {
	o, _, _ := concurrentOrchestrator(t, &fakeJobCreator{t: t})
	prClient := &fakePRClient{files: map[string][]byte{"turnip.yaml": []byte(validTurnipYAML)}}

	require.NoError(t, o.handlePRClosed(context.Background(), prClient, closeEvent()))

	assert.Empty(t, prClient.postedComments())
}

func TestClose_ReopenedWhileReleasePendingStillReleases(t *testing.T) {
	ctx := context.Background()
	o, locks, client := concurrentOrchestrator(t, &fakeJobCreator{t: t})
	id, _ := startApplyAndClose(t, o, client)

	prClient := &fakePRClient{
		files:         map[string][]byte{"turnip.yaml": []byte(validTurnipYAML)},
		modifiedFiles: []string{"a/main.yaml"},
	}
	o.installationClient = func(int64) github.GitHubClient { return prClient }
	reopened := closeEvent()
	reopened.Action = "reopened"
	reopened.PullRequest.Open = true
	require.NoError(t, o.HandlePullRequest(ctx, reopened))

	assert.True(t, lockStatus(t, locks).Locked, "the apply still runs under the Lock")

	finalizedResult(t, o, id, func() {
		require.NoError(t, o.HandleResult(ctx, id, rpc.OperationResult{Success: true, Output: "applied"}))
	})
	requireReleased(t, locks)
}
