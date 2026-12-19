package orchestrator

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/turnip-sh/turnip/internal/github"
	"github.com/turnip-sh/turnip/internal/lock"
)

// fakeCommentClient is a minimal github.GitHubClient for comments.go's
// needs: PostComment and MinimizeComment.
type fakeCommentClient struct {
	github.GitHubClient
	posted         []string
	minimized      []string
	minimizeErr    error
	nextNodeIDSeq  int
	postCommentErr error
	prClosed       bool
	getPRErr       error
	getPRCalls     int
}

func (f *fakeCommentClient) PostComment(ctx context.Context, owner, repo string, prNumber int, body string) (*github.PostedComment, error) {
	if f.postCommentErr != nil {
		return nil, f.postCommentErr
	}
	f.posted = append(f.posted, body)
	f.nextNodeIDSeq++
	return &github.PostedComment{ID: int64(f.nextNodeIDSeq), NodeID: "node-" + string(rune('a'+f.nextNodeIDSeq-1))}, nil
}

func (f *fakeCommentClient) GetPullRequest(ctx context.Context, owner, repo string, prNumber int) (*github.PullRequest, error) {
	f.getPRCalls++
	if f.getPRErr != nil {
		return nil, f.getPRErr
	}
	return &github.PullRequest{Number: prNumber, Open: !f.prClosed}, nil
}

func (f *fakeCommentClient) MinimizeComment(ctx context.Context, nodeID string) error {
	if f.minimizeErr != nil {
		return f.minimizeErr
	}
	f.minimized = append(f.minimized, nodeID)
	return nil
}

func testCommentsOrchestrator(t *testing.T, minimizeFlag bool) (*Orchestrator, *fakeCommentClient) {
	t.Helper()
	client := newTestRedisClient(t)
	o := &Orchestrator{
		plugins:                      testRegistry(),
		catalog:                      testCatalog(),
		records:                      newRecordStore(client),
		triggers:                     newTriggerStore(client),
		redis:                        client,
		locks:                        &fakeLockManager{},
		minimizeOutdatedPlanComments: minimizeFlag,
	}
	return o, &fakeCommentClient{}
}

func TestPostResults_PartitionsByKind(t *testing.T) {
	o, client := testCommentsOrchestrator(t, false)
	results := []github.ProjectResult{
		{ProjectName: "helm-a", Tool: "helmfile", Operation: "diff", Success: true, Output: "plan output"},
		{ProjectName: "helm-b", Tool: "helmfile", Operation: "apply", Success: true, Output: "apply output"},
	}

	o.postResults(context.Background(), client, testRepo, 42, results)

	require.Len(t, client.posted, 2)
	assert.Contains(t, client.posted[0], "plan output")
	assert.Contains(t, client.posted[1], "apply output")
}

func TestPostResults_EmptyGroupPostsNothing(t *testing.T) {
	o, client := testCommentsOrchestrator(t, false)
	results := []github.ProjectResult{
		{ProjectName: "helm-a", Tool: "helmfile", Operation: "diff", Success: true, Output: "plan output"},
	}

	o.postResults(context.Background(), client, testRepo, 42, results)

	require.Len(t, client.posted, 1)
	assert.Contains(t, client.posted[0], "plan output")
}

func TestPostResults_FlagDisabled_NeverMinimizesOrRecords(t *testing.T) {
	o, client := testCommentsOrchestrator(t, false)
	require.NoError(t, o.records.SetPlanCommentRecord(context.Background(), testRepo.Owner, testRepo.Name, 42, []string{"old-node"}))

	results := []github.ProjectResult{{ProjectName: "helm-a", Tool: "helmfile", Operation: "diff", Success: true}}
	o.postResults(context.Background(), client, testRepo, 42, results)

	assert.Empty(t, client.minimized)
	rec, err := o.records.GetPlanCommentRecord(context.Background(), testRepo.Owner, testRepo.Name, 42)
	require.NoError(t, err)
	require.NotNil(t, rec)
	assert.Equal(t, []string{"old-node"}, rec.NodeIDs, "existing record must be left untouched when the flag is off")
}

func TestPostResults_FlagEnabled_ExistingRecord_MinimizesThenPostsFreshAndReplacesRecord(t *testing.T) {
	o, client := testCommentsOrchestrator(t, true)
	require.NoError(t, o.records.SetPlanCommentRecord(context.Background(), testRepo.Owner, testRepo.Name, 42, []string{"old-node-1", "old-node-2"}))

	results := []github.ProjectResult{{ProjectName: "helm-a", Tool: "helmfile", Operation: "diff", Success: true}}
	o.postResults(context.Background(), client, testRepo, 42, results)

	assert.ElementsMatch(t, []string{"old-node-1", "old-node-2"}, client.minimized)
	require.Len(t, client.posted, 1)

	rec, err := o.records.GetPlanCommentRecord(context.Background(), testRepo.Owner, testRepo.Name, 42)
	require.NoError(t, err)
	require.NotNil(t, rec)
	assert.NotEqual(t, []string{"old-node-1", "old-node-2"}, rec.NodeIDs)
}

func TestPostResults_FlagEnabled_NoRecord_SkipsMinimizeButStillPosts(t *testing.T) {
	o, client := testCommentsOrchestrator(t, true)

	results := []github.ProjectResult{{ProjectName: "helm-a", Tool: "helmfile", Operation: "diff", Success: true}}
	o.postResults(context.Background(), client, testRepo, 42, results)

	assert.Empty(t, client.minimized)
	require.Len(t, client.posted, 1)
}

func TestPostResults_ApplyGroup_NeverMinimizesOrRecords(t *testing.T) {
	o, client := testCommentsOrchestrator(t, true)

	results := []github.ProjectResult{{ProjectName: "helm-a", Tool: "helmfile", Operation: "apply", Success: true}}
	o.postResults(context.Background(), client, testRepo, 42, results)

	assert.Empty(t, client.minimized)
	rec, err := o.records.GetPlanCommentRecord(context.Background(), testRepo.Owner, testRepo.Name, 42)
	require.NoError(t, err)
	assert.Nil(t, rec)
}

func TestPostResults_MinimizeFailure_IsSoftAndPostingProceeds(t *testing.T) {
	o, client := testCommentsOrchestrator(t, true)
	client.minimizeErr = errors.New("minimize failed")
	require.NoError(t, o.records.SetPlanCommentRecord(context.Background(), testRepo.Owner, testRepo.Name, 42, []string{"old-node"}))

	results := []github.ProjectResult{{ProjectName: "helm-a", Tool: "helmfile", Operation: "diff", Success: true}}
	o.postResults(context.Background(), client, testRepo, 42, results)

	require.Len(t, client.posted, 1)
}

func TestPostResults_UsesConfiguredPartCap(t *testing.T) {
	// ~70 KB of lines needs 2 parts; a cap of 1 must cut it to one body.
	var out string
	for range 1500 {
		out += "line of plan output that is reasonably long to fill space\n"
	}
	results := []github.ProjectResult{{ProjectName: "web", Tool: "helmfile", Operation: "diff", Success: true, Output: out}}

	o, client := testCommentsOrchestrator(t, false)
	o.maxCommentsPerProject = 1
	o.postResults(context.Background(), client, testRepo, 42, results)
	require.Len(t, client.posted, 1)
	assert.Contains(t, client.posted[0], "earlier lines omitted")

	o, client = testCommentsOrchestrator(t, false)
	o.maxCommentsPerProject = 3
	o.postResults(context.Background(), client, testRepo, 42, results)
	require.Len(t, client.posted, 2)
}

// openPullRequest is the pull request a fake client reports by default:
// open, so a results comment keeps the commands it offers.
func openPullRequest(prNumber int) *github.PullRequest {
	return &github.PullRequest{Number: prNumber, Open: true}
}

func (f *fakePRClient) GetPullRequest(ctx context.Context, owner, repo string, prNumber int) (*github.PullRequest, error) {
	return openPullRequest(prNumber), nil
}

func TestPostResults_ReadsPullRequestOncePerTrigger(t *testing.T) {
	o, client := testCommentsOrchestrator(t, false)
	locks := o.locks.(*fakeLockManager)
	listings := 0
	locks.listLocksFunc = func(context.Context, string) ([]lock.ListedLock, error) {
		listings++
		return nil, nil
	}
	results := []github.ProjectResult{
		{ProjectName: "helm-a", Tool: "helmfile", Operation: "diff", Success: true},
		{ProjectName: "helm-b", Tool: "helmfile", Operation: "apply", Success: true},
	}

	o.postResults(context.Background(), client, testRepo, 42, results)

	require.Len(t, client.posted, 2, "a plan comment and an apply comment")
	assert.Equal(t, 1, client.getPRCalls)
	assert.Equal(t, 1, listings)
}

func TestPostResults_FailedStateReadRendersOpen(t *testing.T) {
	results := []github.ProjectResult{{ProjectName: "helm-a", Tool: "helmfile", Operation: "diff", Success: true}}

	o, open := testCommentsOrchestrator(t, false)
	o.postResults(context.Background(), open, testRepo, 42, results)
	require.Len(t, open.posted, 1)

	o, failing := testCommentsOrchestrator(t, false)
	failing.getPRErr = errors.New("boom")
	o.postResults(context.Background(), failing, testRepo, 42, results)
	require.Len(t, failing.posted, 1)
	assert.Equal(t, open.posted[0], failing.posted[0], "an unreadable state renders as open")

	o, closed := testCommentsOrchestrator(t, false)
	closed.prClosed = true
	o.postResults(context.Background(), closed, testRepo, 42, results)
	require.Len(t, closed.posted, 1)
	assert.NotEqual(t, open.posted[0], closed.posted[0], "a closed pull request renders differently")
}

func TestPostResults_FailedListingFootersFromOwnResults(t *testing.T) {
	results := []github.ProjectResult{{ProjectName: "helm-a", Tool: "helmfile", Operation: "diff", Success: true}}

	o, base := testCommentsOrchestrator(t, false)
	o.postResults(context.Background(), base, testRepo, 42, results)
	require.Len(t, base.posted, 1)

	o, failing := testCommentsOrchestrator(t, false)
	o.locks.(*fakeLockManager).listLocksFunc = func(context.Context, string) ([]lock.ListedLock, error) {
		return nil, errors.New("redis down")
	}
	o.postResults(context.Background(), failing, testRepo, 42, results)

	require.Len(t, failing.posted, 1, "the comment is still posted")
	assert.Equal(t, base.posted[0], failing.posted[0], "the footer speaks for the comment's own results")
}
