package orchestrator

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/turnip-sh/turnip/internal/config"
	"github.com/turnip-sh/turnip/internal/github"
	"github.com/turnip-sh/turnip/internal/jobs"
	"github.com/turnip-sh/turnip/internal/lock"
	"github.com/turnip-sh/turnip/internal/rpc"
)

// An Operation runs at the commits its record names: a plan at the head
// and the base branch's tip as of dispatch, a mutating command at its
// plan's two, with the configuration, the check and the Outcome on the
// plan's commit (design "Where each commit comes from").

const (
	pinnedCommitA = "aaaaaaa1111111111111111111111111111111111"
	pinnedCommitB = "bbbbbbb2222222222222222222222222222222222"
	pinnedBaseM1  = "1111111mmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmm"
	pinnedBaseM2  = "2222222mmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmm"
)

// pinnedYAML is helm-a's configuration with environment as its with:.
func pinnedYAML(environment string) []byte {
	return []byte(`schemaVersion: v1alpha3
projects:
  - name: helm-a
    directory: a
    uses: helmfile@v1.7.4
    with:
      environment: ` + environment + `
`)
}

// pinnedClient serves turnip.yaml per commit and counts each read, over
// sitesClient's record of every check.
type pinnedClient struct {
	*sitesClient

	configs map[string][]byte

	mu    sync.Mutex
	reads []string
}

func newPinnedClient() *pinnedClient {
	return &pinnedClient{sitesClient: newSitesClient(), configs: map[string][]byte{}}
}

func (c *pinnedClient) GetFile(ctx context.Context, owner, repo, path, ref string) ([]byte, error) {
	if path != "turnip.yaml" {
		return c.fakeExecuteClient.GetFile(ctx, owner, repo, path, ref)
	}
	c.mu.Lock()
	c.reads = append(c.reads, ref)
	c.mu.Unlock()
	data, ok := c.configs[ref]
	if !ok {
		return nil, github.ErrFileNotFound
	}
	return data, nil
}

func (c *pinnedClient) configReads() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.reads...)
}

// pinnedOrchestrator is the real lock manager on miniredis, with fake
// Runners whose Pods report a pullable digest, so a plan's result records
// a plan an apply can run.
func pinnedOrchestrator(t *testing.T) (*Orchestrator, *lock.RedisLockManager, *pinnedClient, *fakeJobCreator) {
	t.Helper()
	jobsClient := &fakeJobCreator{t: t, result: github.ProjectResult{Success: true}, statusFn: func(context.Context, string) (*jobs.JobStatus, error) {
		return &jobs.JobStatus{JobFound: true, ImageID: "ghcr.io/helmfile/helmfile@" + testImageDigest}, nil
	}}
	o, _ := testOrchestrator(t, nil, jobsClient)
	locks := lock.NewRedisLockManager(o.redis, testRecords)
	o.locks = locks
	client := newPinnedClient()
	o.installationClient = func(int64) github.GitHubClient { return client }
	return o, locks, client, jobsClient
}

// pinnedTarget is helm-a's operation as the configuration at a commit
// declares it, which is what a command selects at the head.
func pinnedTarget(t *testing.T, environment, operation string) Target {
	t.Helper()
	cfg, err := config.Parse(pinnedYAML(environment), testCatalog())
	require.NoError(t, err)
	return Target{Project: cfg.Projects[0], Operation: operation, TriggeredBy: "alice", Clone: cfg.Clone}
}

func prAt(head string) github.PullRequest {
	pr := testPR
	pr.HeadSHA = head
	return pr
}

// planAt plans helm-a at head with base as the base branch's tip, and
// finalizes the plan with changes, leaving the Lock plan_ready.
func planAt(t *testing.T, o *Orchestrator, client *pinnedClient, head, base, environment string) {
	t.Helper()
	ctx := context.Background()
	client.baseHead = base
	require.Nil(t, o.dispatchOnly(ctx, client, testRepo, prAt(head), pinnedTarget(t, environment, "diff")))
	id := awaitOperation(t, o, "helm-a", "diff")
	require.NoError(t, o.HandleResult(ctx, id, rpc.OperationResult{Success: true, Changes: rpc.ChangeSummary{Add: 1}}))
}

func TestPinnedCommits_PlanRecordsTheHeadAndTheBaseBranchTip(t *testing.T) {
	o, locks, client, jobsClient := pinnedOrchestrator(t)
	ctx := context.Background()
	client.baseHead = pinnedBaseM1

	require.Nil(t, o.dispatchOnly(ctx, client, testRepo, prAt(pinnedCommitA), pinnedTarget(t, "staging", "diff")))
	id := awaitOperation(t, o, "helm-a", "diff")
	rec, err := o.records.get(ctx, id)
	require.NoError(t, err)
	require.NotNil(t, rec)
	assert.Equal(t, pinnedCommitA, rec.HeadSHA)
	assert.Equal(t, pinnedCommitA, rec.Commit, "a plan runs at the head")
	assert.Equal(t, pinnedBaseM1, rec.BaseCommit, "and merges the base branch's tip")
	job := jobsClient.lastCreatedJob()
	require.NotNil(t, job)
	assert.Equal(t, pinnedCommitA, jobEnvValue(t, job, "TURNIP_COMMIT_SHA"))
	assert.Equal(t, pinnedBaseM1, jobEnvValue(t, job, "TURNIP_BASE_SHA"))
	created, _ := client.projectChecks(pinnedTarget(t, "staging", "diff"))
	require.Len(t, created, 1)
	assert.Equal(t, pinnedCommitA, created[0].HeadSHA)
	assert.Empty(t, client.configReads(), "a plan uses the configuration its command was selected with")

	require.NoError(t, o.HandleResult(ctx, id, rpc.OperationResult{Success: true, Changes: rpc.ChangeSummary{Add: 1}}))

	s, err := locks.Snapshot(ctx, sitesKey)
	require.NoError(t, err)
	require.NotNil(t, s)
	require.NotNil(t, s.Plan, "the plan is recorded")
	assert.Equal(t, pinnedCommitA, s.Plan.Commit)
	assert.Equal(t, pinnedBaseM1, s.Plan.BaseCommit)
}

// The base branch's tip is read once for a command, however many of its
// Projects plan.
func TestPinnedCommits_BaseBranchReadOncePerCommand(t *testing.T) {
	o, _, client, _ := pinnedOrchestrator(t)
	counting := &countingBaseClient{pinnedClient: client}
	o.installationClient = func(int64) github.GitHubClient { return counting }
	ctx := context.Background()

	a := testHelmfileTarget()
	b := testHelmfileTarget()
	b.Project.Name, b.Project.Directory = "helm-b", "b"
	results := o.runCommand(t, ctx, counting, testRepo, testPR, 1, []Target{a, b})

	require.Len(t, results, 2)
	assert.Equal(t, 1, counting.count(), "one read for the command's two plans")
}

type countingBaseClient struct {
	*pinnedClient

	mu    sync.Mutex
	reads int
}

func (c *countingBaseClient) GetBranchHead(ctx context.Context, owner, repo, branch string) (string, error) {
	c.mu.Lock()
	c.reads++
	c.mu.Unlock()
	return c.pinnedClient.GetBranchHead(ctx, owner, repo, branch)
}

func (c *countingBaseClient) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reads
}

func TestPinnedCommits_ApplyAfterTheHeadMoved(t *testing.T) {
	o, _, client, jobsClient := pinnedOrchestrator(t)
	ctx := context.Background()
	client.configs[pinnedCommitA] = pinnedYAML("staging")
	client.configs[pinnedCommitB] = pinnedYAML("production")
	planAt(t, o, client, pinnedCommitA, pinnedBaseM1, "staging")

	// B is pushed and the base branch moves; the command is selected at B.
	client.baseHead = pinnedBaseM2
	apply := pinnedTarget(t, "production", "apply")
	bindFakeRunner(o)
	results := o.runCommand(t, ctx, client, testRepo, prAt(pinnedCommitB), 1, []Target{apply})

	require.Len(t, results, 1)
	r := results[0]
	require.True(t, r.Success, r.Output)

	job := jobsClient.lastCreatedJob()
	require.NotNil(t, job)
	assert.Equal(t, pinnedCommitA, jobEnvValue(t, job, "TURNIP_COMMIT_SHA"), "the apply checks out its plan's commit")
	assert.Equal(t, pinnedBaseM1, jobEnvValue(t, job, "TURNIP_BASE_SHA"), "and merges its plan's base commit")
	assert.JSONEq(t, `{"environment":"staging"}`, jobEnvValue(t, job, "TURNIP_TOOL_CONFIG"), "the Project as A declares it, so helmfile runs --environment staging")
	assert.Equal(t, []string{pinnedCommitA}, client.configReads(), "the configuration is read at A, once")

	created, updated := client.projectChecks(apply)
	require.Len(t, created, 1)
	assert.Equal(t, pinnedCommitA, created[0].HeadSHA, "the check is created on the plan's commit")
	require.Len(t, updated, 1)
	assert.Equal(t, "success", updated[0].Conclusion)

	atA, err := o.records.ReadPRStatus(ctx, prRef{Owner: testRepo.Owner, Repo: testRepo.Name, PRNumber: testPR.Number, HeadSHA: pinnedCommitA})
	require.NoError(t, err)
	assert.Equal(t, OutcomeApplied, atA.Projects["helm-a"].Outcome, "the Outcome is A's")
	atB, err := o.records.ReadPRStatus(ctx, prRef{Owner: testRepo.Owner, Repo: testRepo.Name, PRNumber: testPR.Number, HeadSHA: pinnedCommitB})
	require.NoError(t, err)
	assert.Empty(t, atB.Projects, "B's record is unchanged")

	assert.Equal(t, pinnedCommitA, r.PlanCommit, "the trailer names the plan's commit")
	assert.Equal(t, pinnedCommitB, r.HeadCommit, "and the head when the command was given")
}

func TestPinnedCommits_ApplyAfterTheBaseBranchMoved(t *testing.T) {
	o, _, client, jobsClient := pinnedOrchestrator(t)
	ctx := context.Background()
	planAt(t, o, client, pinnedCommitA, pinnedBaseM1, "staging")

	client.baseHead = pinnedBaseM2
	apply := pinnedTarget(t, "staging", "apply")
	bindFakeRunner(o)
	results := o.runCommand(t, ctx, client, testRepo, prAt(pinnedCommitA), 1, []Target{apply})

	require.Len(t, results, 1)
	require.True(t, results[0].Success, results[0].Output)
	job := jobsClient.lastCreatedJob()
	require.NotNil(t, job)
	assert.Equal(t, pinnedCommitA, jobEnvValue(t, job, "TURNIP_COMMIT_SHA"))
	assert.Equal(t, pinnedBaseM1, jobEnvValue(t, job, "TURNIP_BASE_SHA"), "M1, the plan's, not the tip M2")
	assert.Empty(t, client.configReads(), "the plan ran at the head, whose configuration is already parsed")
	assert.Equal(t, pinnedCommitA, results[0].PlanCommit)
	assert.Equal(t, pinnedCommitA, results[0].HeadCommit)
}

func TestPinnedCommits_BaseBranchUnreadableRefusesThePlan(t *testing.T) {
	o, locks, client, jobsClient := pinnedOrchestrator(t)
	ctx := context.Background()
	client.baseHeadErr = errors.New("502 bad gateway")
	plan := pinnedTarget(t, "staging", "diff")

	refused := o.dispatchOnly(ctx, client, testRepo, prAt(pinnedCommitA), plan)

	require.NotNil(t, refused)
	assert.False(t, refused.Success)
	assert.Equal(t, "reading base branch main: 502 bad gateway", refused.Output)
	assert.Zero(t, jobsClient.createCount(), "no Runner Job")
	status, err := locks.GetLockStatus(ctx, sitesKey)
	require.NoError(t, err)
	assert.False(t, status != nil && status.Locked, "no Lock is taken")
	assert.Empty(t, operationKeys(t, o), "no Operation Record")

	created, updated := client.projectChecks(plan)
	require.Len(t, created, 1)
	assert.Empty(t, updated)
	assert.Equal(t, pinnedCommitA, created[0].HeadSHA)
	assert.Equal(t, "completed", created[0].Status)
	assert.Equal(t, "failure", created[0].Conclusion)
	assert.Equal(t, "base branch could not be read", created[0].Title)
	assert.Equal(t, refused.Output, created[0].Summary)

	st, err := o.records.ReadPRStatus(ctx, prRef{Owner: testRepo.Owner, Repo: testRepo.Name, PRNumber: testPR.Number, HeadSHA: pinnedCommitA})
	require.NoError(t, err)
	assert.Equal(t, ProjectEntry{Outcome: OutcomeNotPlanned, Operation: "diff"}, st.Projects["helm-a"], "turnip's own failure leaves the Project not planned")
}

// A mutating command never reads the base branch: it merges its plan's.
func TestPinnedCommits_MutatingCommandDoesNotReadTheBaseBranch(t *testing.T) {
	o, _, client, jobsClient := pinnedOrchestrator(t)
	ctx := context.Background()
	planAt(t, o, client, pinnedCommitA, pinnedBaseM1, "staging")
	client.baseHeadErr = errors.New("502 bad gateway")

	require.Nil(t, o.dispatchOnly(ctx, client, testRepo, prAt(pinnedCommitA), pinnedTarget(t, "staging", "apply")))
	assert.Equal(t, pinnedBaseM1, jobEnvValue(t, jobsClient.lastCreatedJob(), "TURNIP_BASE_SHA"))
}

func TestPinnedCommits_ConfigurationAtThePlanCommitRefusesTheApply(t *testing.T) {
	for _, tc := range []struct {
		name   string
		config []byte // turnip.yaml at A; nil when there is none
		reason string
	}{
		{
			name:   "unreadable",
			reason: "reading the configuration at aaaaaaa: orchestrator: no turnip configuration found at",
		},
		{
			name: "no longer declares the project",
			config: []byte(`schemaVersion: v1alpha3
projects:
  - name: other
    directory: other
    uses: helmfile@v1.7.4
`),
			reason: `reading the configuration at aaaaaaa: project "helm-a" is not declared there`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, locks, client, jobsClient := pinnedOrchestrator(t)
			ctx := context.Background()
			planAt(t, o, client, pinnedCommitA, pinnedBaseM1, "staging")
			if tc.config != nil {
				client.configs[pinnedCommitA] = tc.config
			}
			ref := prRef{Owner: testRepo.Owner, Repo: testRepo.Name, PRNumber: testPR.Number, HeadSHA: pinnedCommitA}
			before, err := o.records.ReadPRStatus(ctx, ref)
			require.NoError(t, err)
			jobsBefore := jobsClient.createCount()
			apply := pinnedTarget(t, "production", "apply")

			refused := o.dispatchOnly(ctx, client, testRepo, prAt(pinnedCommitB), apply)

			require.NotNil(t, refused)
			assert.False(t, refused.Success)
			assert.Contains(t, refused.Output, tc.reason)
			assert.Equal(t, jobsBefore, jobsClient.createCount(), "no Runner Job")
			created, updated := client.projectChecks(apply)
			assert.Empty(t, created, "a refused mutating command creates no check")
			assert.Empty(t, updated)
			after, err := o.records.ReadPRStatus(ctx, ref)
			require.NoError(t, err)
			assert.Equal(t, before.Projects, after.Projects, "the turnip record is unchanged")
			s, err := locks.Snapshot(ctx, sitesKey)
			require.NoError(t, err)
			require.NotNil(t, s)
			assert.Equal(t, lock.StatePlanReady, s.Status.State, "the Lock is unchanged")
			assert.Nil(t, s.Running, "nothing was admitted")
		})
	}
}

// Two Projects whose plans ran at the same older commit read its
// configuration once for the command.
func TestPinnedCommits_ConfigurationReadOncePerCommit(t *testing.T) {
	o, _, client, _ := pinnedOrchestrator(t)
	ctx := context.Background()
	twoProjects := func(environment string) []byte {
		return []byte(`schemaVersion: v1alpha3
projects:
  - name: helm-a
    directory: a
    uses: helmfile@v1.7.4
    with:
      environment: ` + environment + `
  - name: helm-b
    directory: b
    uses: helmfile@v1.7.4
`)
	}
	client.configs[pinnedCommitA] = twoProjects("staging")
	cfgA, err := config.Parse(twoProjects("staging"), testCatalog())
	require.NoError(t, err)
	client.baseHead = pinnedBaseM1
	for _, p := range cfgA.Projects {
		require.Nil(t, o.dispatchOnly(ctx, client, testRepo, prAt(pinnedCommitA), Target{Project: p, Operation: "diff", TriggeredBy: "auto"}))
		id := awaitOperation(t, o, p.Name, "diff")
		require.NoError(t, o.HandleResult(ctx, id, rpc.OperationResult{Success: true, Changes: rpc.ChangeSummary{Add: 1}}))
	}

	cfgB, err := config.Parse(twoProjects("production"), testCatalog())
	require.NoError(t, err)
	var targets []Target
	for _, p := range cfgB.Projects {
		targets = append(targets, Target{Project: p, Operation: "apply", TriggeredBy: "alice"})
	}
	bindFakeRunner(o)
	results := o.runCommand(t, ctx, client, testRepo, prAt(pinnedCommitB), 1, targets)

	require.Len(t, results, 2)
	for _, r := range results {
		assert.True(t, r.Success, r.Output)
		assert.Equal(t, pinnedCommitA, r.PlanCommit)
	}
	assert.Equal(t, []string{pinnedCommitA}, client.configReads(), "one read of A for both Projects")
}
