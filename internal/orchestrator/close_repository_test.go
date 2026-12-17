package orchestrator

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Feature: fix-lock-release-on-close, task 3.1. Closing a pull request
// releases every Lock it holds in the repository, including one the head
// commit's turnip.yaml no longer names, and leaves other pull requests'
// Locks and other repositories' Locks alone.

func TestClose_ReleasesAnUnnamedProjectAndLeavesOthersAlone(t *testing.T) {
	ctx := context.Background()
	o, locks, _ := concurrentOrchestrator(t, &fakeJobCreator{t: t})

	const (
		closeRepoWeb    = "owner/repo/web"
		closeRepoHelm   = "owner/repo/helm-a"
		closeRepoOther  = "owner/repo-two/web"
		closeRepoOtherP = 7
	)
	acquireIdle(t, locks, closeRepoWeb, testPR.Number, "alice")
	acquireIdle(t, locks, closeRepoHelm, closeRepoOtherP, "bob")
	acquireIdle(t, locks, closeRepoOther, testPR.Number, "alice")

	// validTurnipYAML names only helm-a: web is gone from the head commit.
	prClient := &fakePRClient{files: map[string][]byte{"turnip.yaml": []byte(validTurnipYAML)}}
	require.NoError(t, o.handlePRClosed(ctx, prClient, closeEvent()))

	web, err := locks.GetLockStatus(ctx, closeRepoWeb)
	require.NoError(t, err)
	assert.True(t, web == nil || !web.Locked, "web in owner/repo is released")

	helm, err := locks.GetLockStatus(ctx, closeRepoHelm)
	require.NoError(t, err)
	require.NotNil(t, helm)
	assert.True(t, helm.Locked, "another pull request's Lock is left alone")
	assert.Equal(t, closeRepoOtherP, helm.PRNumber)

	other, err := locks.GetLockStatus(ctx, closeRepoOther)
	require.NoError(t, err)
	require.NotNil(t, other)
	assert.True(t, other.Locked, "the other repository's Lock is left alone")
	assert.Equal(t, testPR.Number, other.PRNumber)

	posted := prClient.postedComments()
	require.Len(t, posted, 1)
	assert.Equal(t, "Unlocked the following projects since this PR closed:\n- web\n", posted[0])
}
