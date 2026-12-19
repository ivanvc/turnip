package orchestrator

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/turnip-sh/turnip/internal/github"
	"github.com/turnip-sh/turnip/internal/lock"
)

// afterCloseClient is a sitesClient that records the comments posted, so a
// test reads the footer and the sections as the pull request shows them.
type afterCloseClient struct {
	*sitesClient
	bodies []string
}

func (c *afterCloseClient) PostComment(_ context.Context, _, _ string, _ int, body string) (*github.PostedComment, error) {
	c.bodies = append(c.bodies, body)
	return &github.PostedComment{ID: int64(len(c.bodies)), NodeID: "node"}, nil
}

func afterCloseSetup(t *testing.T) (*Orchestrator, *afterCloseClient) {
	t.Helper()
	o, _, sites := concurrentOrchestrator(t, &fakeJobCreator{t: t})
	return o, &afterCloseClient{sitesClient: sites}
}

// afterCloseHold leaves testPR holding the named Projects' Locks, idle.
func afterCloseHold(t *testing.T, o *Orchestrator, names ...string) {
	t.Helper()
	for _, name := range names {
		acquireIdle(t, o.locks, "owner/repo/"+name, testPR.Number, "alice")
	}
}

func afterCloseResult(name, operation string, locked, released bool) github.ProjectResult {
	return github.ProjectResult{
		ProjectName: name, Tool: "helmfile", Operation: operation, Success: true,
		Output: "output", Changes: github.ChangeCounts{Add: 1},
		PlanOperation: "diff", ApplyOperation: "apply",
		Locked: locked, LockReleased: released,
	}
}

// afterCloseComment posts results and returns the one comment body.
func afterCloseComment(t *testing.T, o *Orchestrator, client *afterCloseClient, results ...github.ProjectResult) string {
	t.Helper()
	o.postResults(context.Background(), client, testRepo, testPR.Number, results)
	require.Len(t, client.bodies, 1, "the comment is posted")
	return client.bodies[0]
}

const (
	afterCloseApplyLine  = "Apply just this project"
	afterCloseReplanLine = "Re-plan it"
	afterCloseUnlockLine = "Release its lock"
	afterCloseCommands   = "`/turnip apply` or `/turnip unlock`"
)

func afterCloseNoCommands(t *testing.T, body string) {
	t.Helper()
	assert.NotContains(t, body, afterCloseApplyLine)
	assert.NotContains(t, body, afterCloseReplanLine)
	assert.NotContains(t, body, afterCloseUnlockLine)
	assert.NotContains(t, body, afterCloseCommands)
}

func TestAfterClose_FooterLockOnAProjectTheCommentDoesNotCarry(t *testing.T) {
	o, client := afterCloseSetup(t)
	afterCloseHold(t, o, "helm-a", "helm-b")

	body := afterCloseComment(t, o, client, afterCloseResult("helm-a", "diff", true, false))

	assert.Contains(t, body, "This pull request holds locks on `helm-a`, `helm-b` until applied or released.")
	assert.True(t, strings.HasSuffix(strings.TrimSpace(body), afterCloseCommands), body)
}

func TestAfterClose_FooterApplyReleasingOneOfTwoLocks(t *testing.T) {
	o, client := afterCloseSetup(t)
	afterCloseHold(t, o, "helm-b")

	body := afterCloseComment(t, o, client, afterCloseResult("helm-a", "apply", false, true))

	assert.Contains(t, body, "This pull request released its lock on `helm-a`. It still holds a lock on `helm-b` until applied or released.")
	assert.True(t, strings.HasSuffix(strings.TrimSpace(body), afterCloseCommands), body)
}

func TestAfterClose_FooterLastLockReleased(t *testing.T) {
	o, client := afterCloseSetup(t)

	body := afterCloseComment(t, o, client, afterCloseResult("helm-a", "apply", false, true))

	const footer = "This pull request released its lock on `helm-a` and holds no other locks."
	assert.True(t, strings.HasSuffix(strings.TrimSpace(body), footer), body)
	assert.NotContains(t, body, afterCloseCommands)
}

func TestAfterClose_FooterLockTheCloseDidNotRelease(t *testing.T) {
	o, client := afterCloseSetup(t)
	afterCloseHold(t, o, "helm-a")
	client.prClosed = true

	body := afterCloseComment(t, o, client, afterCloseResult("helm-a", "diff", true, false))

	const footer = "This pull request is closed. It still holds a lock on `helm-a`. Reopen and close the pull request to release it."
	assert.True(t, strings.HasSuffix(strings.TrimSpace(body), footer), body)
	afterCloseNoCommands(t, body)
}

func TestAfterClose_FooterLocksCannotBeRead(t *testing.T) {
	o, client := afterCloseSetup(t)
	o.locks = &fakeLockManager{listLocksFunc: func(context.Context, string) ([]lock.ListedLock, error) {
		return nil, errors.New("redis down")
	}}

	body := afterCloseComment(t, o, client, afterCloseResult("helm-a", "apply", false, true))

	const footer = "This pull request released its lock on `helm-a`."
	assert.True(t, strings.HasSuffix(strings.TrimSpace(body), footer), body)
	assert.NotContains(t, body, "holds no other locks")
}

func TestAfterClose_FooterStateCannotBeRead(t *testing.T) {
	o, client := afterCloseSetup(t)
	afterCloseHold(t, o, "helm-a")
	client.getPRErr = errors.New("github down")

	body := afterCloseComment(t, o, client, afterCloseResult("helm-a", "diff", true, false))

	assert.Contains(t, body, afterCloseApplyLine)
	assert.Contains(t, body, afterCloseReplanLine)
	assert.Contains(t, body, afterCloseUnlockLine)
	assert.Contains(t, body, "This pull request holds a lock on `helm-a` until applied or released.")
	assert.NotContains(t, body, "is closed")
}

func TestAfterClose_TrailerResultAfterTheClose(t *testing.T) {
	o, client := afterCloseSetup(t)
	client.prClosed = true

	body := afterCloseComment(t, o, client, afterCloseResult("helm-a", "diff", false, true))

	afterCloseNoCommands(t, body)
	assert.Contains(t, body, "This pull request is closed and holds no locks.")
}

func TestAfterClose_TrailerClosedPullRequestStillHoldingALock(t *testing.T) {
	o, client := afterCloseSetup(t)
	afterCloseHold(t, o, "helm-a")
	client.prClosed = true

	body := afterCloseComment(t, o, client, afterCloseResult("helm-a", "diff", true, false))

	afterCloseNoCommands(t, body)
}
