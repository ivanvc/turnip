package orchestrator

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/turnip-sh/turnip/internal/config"
	"github.com/turnip-sh/turnip/internal/github"
	"github.com/turnip-sh/turnip/internal/lock"
	"github.com/turnip-sh/turnip/internal/rpc"
)

// The pinned flow end to end through the webhook and comment handlers
// (fix-concurrent-operations task 6.2): a push during a plan, the plan's
// commit and base commit pinned in its Lock, and a mutating command that
// runs at them however far the head and the base branch have moved.

const pinnedFlowYAML = `schemaVersion: v1alpha3
projects:
  - name: web
    directory: web
    uses: helmfile@v1.7.4
    whenModified:
      - "web/**"
  - name: api
    directory: api
    uses: helmfile@v1.7.4
    whenModified:
      - "api/**"
`

// flowClient is everything the pull_request and issue_comment handlers
// ask of GitHub, over pinnedClient's per-commit configuration and its
// record of every check.
type flowClient struct {
	*pinnedClient

	fmu      sync.Mutex
	head     string
	modified []string
	posted   []string
}

func (c *flowClient) setHead(head string, modified ...string) {
	c.fmu.Lock()
	defer c.fmu.Unlock()
	c.head, c.modified = head, modified
}

func (c *flowClient) IsCollaborator(context.Context, string, string, string) (bool, error) {
	return true, nil
}

func (c *flowClient) GetCollaboratorPermission(context.Context, string, string, string) (string, error) {
	return "write", nil
}

func (c *flowClient) GetPullRequest(context.Context, string, string, int) (*github.PullRequest, error) {
	c.fmu.Lock()
	defer c.fmu.Unlock()
	return &github.PullRequest{Number: testPR.Number, HeadSHA: c.head, BaseRef: "main", Open: true,
		HeadRepo: github.Repository{Owner: testRepo.Owner, Name: testRepo.Name}}, nil
}

func (c *flowClient) GetModifiedFiles(context.Context, string, string, int) ([]string, error) {
	c.fmu.Lock()
	defer c.fmu.Unlock()
	return append([]string(nil), c.modified...), nil
}

func (c *flowClient) PostComment(_ context.Context, _, _ string, _ int, body string) (*github.PostedComment, error) {
	c.fmu.Lock()
	defer c.fmu.Unlock()
	c.posted = append(c.posted, body)
	return &github.PostedComment{ID: int64(len(c.posted)), NodeID: "node"}, nil
}

func (c *flowClient) comments() []string {
	c.fmu.Lock()
	defer c.fmu.Unlock()
	return append([]string(nil), c.posted...)
}

type pinnedFlow struct {
	t      *testing.T
	o      *Orchestrator
	locks  *lock.RedisLockManager
	client *flowClient
	jobs   *fakeJobCreator
}

func newPinnedFlow(t *testing.T) *pinnedFlow {
	t.Helper()
	o, locks, pc, jobsClient := pinnedOrchestrator(t)
	// No Runner reports until the test says so.
	jobsClient.orch = nil
	pc.configs[pinnedCommitA] = []byte(pinnedFlowYAML)
	pc.configs[pinnedCommitB] = []byte(pinnedFlowYAML)
	client := &flowClient{pinnedClient: pc}
	o.installationClient = func(int64) github.GitHubClient { return client }
	return &pinnedFlow{t: t, o: o, locks: locks, client: client, jobs: jobsClient}
}

func (f *pinnedFlow) comment(body string) {
	f.t.Helper()
	event := &github.WebhookEvent{
		Action:       "created",
		Repository:   testRepo,
		PullRequest:  &github.PullRequest{Number: testPR.Number},
		Comment:      &github.Comment{Body: body, Author: "alice"},
		Installation: github.Installation{ID: 1},
	}
	require.NoError(f.t, f.o.HandleIssueComment(context.Background(), event))
}

func (f *pinnedFlow) push(head string) {
	f.t.Helper()
	event := &github.WebhookEvent{
		Action:     "synchronize",
		Repository: testRepo,
		PullRequest: &github.PullRequest{Number: testPR.Number, HeadSHA: head, BaseRef: "main",
			HeadRepo: github.Repository{Owner: testRepo.Owner, Name: testRepo.Name}},
		Installation: github.Installation{ID: 1},
	}
	require.NoError(f.t, f.o.HandlePullRequest(context.Background(), event))
}

func (f *pinnedFlow) finishPlan(project string) {
	f.t.Helper()
	id := awaitOperation(f.t, f.o, project, "diff")
	require.NoError(f.t, f.o.HandleResult(context.Background(), id, rpc.OperationResult{Success: true, Changes: rpc.ChangeSummary{Add: 1}}))
}

func (f *pinnedFlow) snapshot(project string) *lock.Snapshot {
	f.t.Helper()
	s, err := f.locks.Snapshot(context.Background(), "owner/repo/"+project)
	require.NoError(f.t, err)
	require.NotNil(f.t, s)
	return s
}

func (f *pinnedFlow) entry(head, project string) ProjectEntry {
	f.t.Helper()
	st, err := f.o.records.ReadPRStatus(context.Background(),
		prRef{Owner: testRepo.Owner, Repo: testRepo.Name, PRNumber: testPR.Number, HeadSHA: head})
	require.NoError(f.t, err)
	return st.Projects[project]
}

func flowTarget(project, operation string) Target {
	return Target{Project: config.Project{Name: project}, Operation: operation}
}

func (f *pinnedFlow) awaitDone() {
	f.t.Helper()
	require.Eventually(f.t, func() bool { return len(triggerKeys(f.t, f.o)) == 0 },
		5*time.Second, time.Millisecond, "every trigger is finished and posted")
}

func lastContaining(comments []string, substr string) (string, bool) {
	for i := len(comments) - 1; i >= 0; i-- {
		if strings.Contains(comments[i], substr) {
			return comments[i], true
		}
	}
	return "", false
}

func TestPinnedFlow_PushDuringPlanThenApplyRunsAtThePlan(t *testing.T) {
	f := newPinnedFlow(t)
	ctx := context.Background()
	f.client.baseHead = pinnedBaseM1
	f.client.setHead(pinnedCommitA)

	f.comment("/turnip diff web")
	planID := awaitOperation(t, f.o, "web", "diff")

	// B is pushed while A's plan runs: its automatic plan is refused.
	f.client.setHead(pinnedCommitB, "web/main.tf")
	f.push(pinnedCommitB)
	require.Eventually(t, func() bool {
		created, _ := f.client.projectChecks(flowTarget("web", "diff"))
		for _, c := range created {
			if c.HeadSHA == pinnedCommitB {
				return true
			}
		}
		return false
	}, 5*time.Second, time.Millisecond, "the refused plan's check on B")
	created, _ := f.client.projectChecks(flowTarget("web", "diff"))
	var onB []github.CheckRunOptions
	for _, c := range created {
		if c.HeadSHA == pinnedCommitB {
			onB = append(onB, c)
		}
	}
	require.Len(t, onB, 1)
	assert.Equal(t, "queued", onB[0].Status)
	assert.Equal(t, "diff running, re-plan once it finishes", onB[0].Title)
	// The refusal records its Outcome after it creates the check.
	want := ProjectEntry{Outcome: OutcomeNotPlanned, Operation: "diff", Running: "diff"}
	assert.Eventually(t, func() bool { return f.entry(pinnedCommitB, "web") == want }, 5*time.Second, time.Millisecond,
		"B's turnip record reads: not planned, diff running")

	// The plan at A finishes.
	require.NoError(t, f.o.HandleResult(ctx, planID, rpc.OperationResult{Success: true, Changes: rpc.ChangeSummary{Add: 1}}))
	f.awaitDone()
	s := f.snapshot("web")
	assert.Equal(t, lock.StatePlanReady, s.Status.State)
	require.NotNil(t, s.Plan)
	assert.Equal(t, pinnedCommitA, s.Plan.Commit)
	assert.Equal(t, pinnedBaseM1, s.Plan.BaseCommit)

	// The base branch moves, and the apply is commented on B.
	f.client.baseHead = pinnedBaseM2
	bindFakeRunner(f.o)
	f.comment("/turnip apply web")
	f.awaitDone()
	f.jobs.waitForReports()

	job := f.jobs.lastCreatedJob()
	require.NotNil(t, job)
	assert.Equal(t, pinnedCommitA, jobEnvValue(t, job, "TURNIP_COMMIT_SHA"))
	assert.Equal(t, pinnedBaseM1, jobEnvValue(t, job, "TURNIP_BASE_SHA"))

	applyCreated, applyUpdated := f.client.projectChecks(flowTarget("web", "apply"))
	require.Len(t, applyCreated, 1)
	assert.Equal(t, pinnedCommitA, applyCreated[0].HeadSHA, "the apply's check is created on A")
	require.Len(t, applyUpdated, 1)
	assert.Equal(t, "success", applyUpdated[0].Conclusion)

	assert.Equal(t, OutcomeApplied, f.entry(pinnedCommitA, "web").Outcome, "A's record shows web applied")
	assert.Equal(t, ProjectEntry{Outcome: OutcomeNotPlanned, Operation: "diff", Running: "diff"}, f.entry(pinnedCommitB, "web"), "B's is unchanged")

	body, ok := lastContaining(f.client.comments(), "Ran the plan made at")
	require.True(t, ok, "the results comment names the plan's commit: %v", f.client.comments())
	assert.Contains(t, body, "Ran the plan made at aaaaaaa, not the pull request's head (bbbbbbb). "+
		"Its result counts toward the `turnip` check of aaaaaaa only.")
}

func TestPinnedFlow_PushLeavesAnUnmatchedProjectsPlanInPlace(t *testing.T) {
	f := newPinnedFlow(t)
	f.client.baseHead = pinnedBaseM1
	f.client.setHead(pinnedCommitA)

	f.comment("/turnip diff api")
	f.finishPlan("api")
	f.awaitDone()
	require.Equal(t, lock.StatePlanReady, f.snapshot("api").Status.State)

	// B touches web only: web is planned, api is not matched.
	f.client.setHead(pinnedCommitB, "web/main.tf")
	f.push(pinnedCommitB)
	f.finishPlan("web")
	f.awaitDone()

	s := f.snapshot("api")
	assert.Equal(t, lock.StatePlanReady, s.Status.State, "api's plan survives the push")
	require.NotNil(t, s.Plan)
	assert.Equal(t, pinnedCommitA, s.Plan.Commit)

	bindFakeRunner(f.o)
	f.comment("/turnip apply api")
	f.awaitDone()
	f.jobs.waitForReports()

	job := f.jobs.lastCreatedJob()
	require.NotNil(t, job)
	assert.Equal(t, pinnedCommitA, jobEnvValue(t, job, "TURNIP_COMMIT_SHA"), "the apply runs at A")
	body, ok := lastContaining(f.client.comments(), "Ran the plan made at")
	require.True(t, ok, "the commit line is drawn: %v", f.client.comments())
	assert.Contains(t, body, "Ran the plan made at aaaaaaa, not the pull request's head (bbbbbbb).")
}
