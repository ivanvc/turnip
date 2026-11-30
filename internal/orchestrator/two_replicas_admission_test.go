package orchestrator

import (
	"context"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/turnip-sh/turnip/internal/github"
	"github.com/turnip-sh/turnip/internal/lock"
)

// Task 6.1: two replicas dispatching for one Project at the same moment,
// through the whole path (the record built, the admission script, the check
// run, the Job). Each replica has its own redis connection to one
// miniredis, its own real lock manager, Job creator and GitHub client, so
// the only thing they share is Redis. Fake Runners never report: an
// admitted Operation stays running.

type racingReplica struct {
	o      *Orchestrator
	jobs   *fakeJobCreator
	client *sitesClient
}

func newRacingReplicas(t *testing.T) (a, b *racingReplica) {
	t.Helper()
	mr := miniredis.RunT(t)
	make1 := func() *racingReplica {
		rc := redis.NewClient(&redis.Options{Addr: mr.Addr(), MaxRetries: -1})
		t.Cleanup(func() { _ = rc.Close() })
		jobsClient := &fakeJobCreator{t: t, result: github.ProjectResult{Success: true}}
		client := newSitesClient()
		o := &Orchestrator{
			locks:              lock.NewRedisLockManager(rc, testRecords),
			jobs:               jobsClient,
			plugins:            testRegistry(),
			catalog:            testCatalog(),
			records:            newRecordStore(rc),
			triggers:           newTriggerStore(rc),
			redis:              rc,
			installationClient: func(int64) github.GitHubClient { return client },
			allowedOverrides:   defaultAllowedOverrides(),
			startTimeout:       5 * time.Minute,
			sweepInterval:      30 * time.Second,
		}
		return &racingReplica{o: o, jobs: jobsClient, client: client}
	}
	return make1(), make1()
}

func (r *racingReplica) dispatch(pr github.PullRequest, target Target) *github.ProjectResult {
	return r.o.dispatchOnly(context.Background(), r.client, testRepo, pr, target)
}

func racingTarget(project, operation string) Target {
	target := testHelmfileTarget()
	target.Project.Name = project
	target.Project.Directory = project
	target.Operation = operation
	target.TriggeredBy = "alice"
	return target
}

// racingSeedPlanReady leaves pr holding project's Lock in plan_ready with
// nothing running, through replica r.
func racingSeedPlanReady(t *testing.T, r *racingReplica, pr github.PullRequest, project string) {
	t.Helper()
	ctx := context.Background()
	key := projectKey(testRepo.Owner, testRepo.Name, project)
	adm := testAdmission("diff")
	res, err := r.o.locks.AcquireForPlan(ctx, key, pr.Number, "auto", adm)
	require.NoError(t, err)
	require.True(t, res.Admitted)
	tr, err := r.o.locks.Apply(ctx, key, pr.Number, adm.Running.ID, lock.EventPlanApplicable, &lock.PlanRecord{
		Data:        []byte("plan-data"),
		ImageDigest: testImageDigest,
		Commit:      pr.HeadSHA,
	})
	require.NoError(t, err)
	require.Equal(t, lock.StatePlanReady, tr.To)
	require.NoError(t, r.o.records.Delete(ctx, adm.Running.ID))
}

// race runs every fn at once, behind a barrier, and returns their results
// in order.
func race(fns ...func() *github.ProjectResult) []*github.ProjectResult {
	out := make([]*github.ProjectResult, len(fns))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, fn := range fns {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			out[i] = fn()
		}()
	}
	close(start)
	wg.Wait()
	return out
}

func racingJobs(rs ...*racingReplica) int {
	n := 0
	for _, r := range rs {
		n += r.jobs.createCount()
	}
	return n
}

// racingInProgressChecks counts the running Project_Checks created for
// project across the replicas, whatever the operation.
func racingInProgressChecks(project string, rs ...*racingReplica) int {
	n := 0
	for _, r := range rs {
		r.client.mu.Lock()
		for _, c := range r.client.created {
			if c.Status == "in_progress" && (c.Name == checkRunName(project, "diff") || c.Name == checkRunName(project, "apply")) {
				n++
			}
		}
		r.client.mu.Unlock()
	}
	return n
}

func racingCreatedChecks(project, operation string, rs ...*racingReplica) int {
	n := 0
	for _, r := range rs {
		created, _ := r.client.projectChecks(racingTarget(project, operation))
		n += len(created)
	}
	return n
}

func TestTwoReplicasAdmission_ConcurrentAppliesAdmitOne(t *testing.T) {
	a, b := newRacingReplicas(t)
	racingSeedPlanReady(t, a, testPR, "web")

	res := race(
		func() *github.ProjectResult { return a.dispatch(testPR, racingTarget("web", "apply")) },
		func() *github.ProjectResult { return b.dispatch(testPR, racingTarget("web", "apply")) },
	)

	var admitted, refused []*github.ProjectResult
	for _, r := range res {
		if r == nil {
			admitted = append(admitted, r)
		} else {
			refused = append(refused, r)
		}
	}
	require.Len(t, admitted, 1, "exactly one apply is admitted")
	require.Len(t, refused, 1)
	assert.False(t, refused[0].Success)
	assert.Equal(t, "`apply` is already running for this project; try again once it finishes", refused[0].Output)
	assert.Equal(t, 1, racingJobs(a, b), "one Runner Job across both replicas")
	assert.Equal(t, 1, racingCreatedChecks("web", "apply", a, b), "one check run across both replicas")

	ops := dispatchedOperations(t, a.o)
	assert.Len(t, ops, 1)
	assert.Contains(t, ops, "web:apply")
	status, err := a.o.locks.GetLockStatus(context.Background(), projectKey(testRepo.Owner, testRepo.Name, "web"))
	require.NoError(t, err)
	require.NotNil(t, status.Running)
	assert.Equal(t, "apply", status.Running.Operation)
	assert.Equal(t, ops["web:apply"], status.Running.ID, "the Lock names the admitted Operation's record")
}

func TestTwoReplicasAdmission_PlanAndApplyRacingAdmitOne(t *testing.T) {
	a, b := newRacingReplicas(t)
	racingSeedPlanReady(t, a, testPR, "web")

	res := race(
		func() *github.ProjectResult { return a.dispatch(testPR, racingTarget("web", "diff")) },
		func() *github.ProjectResult { return b.dispatch(testPR, racingTarget("web", "apply")) },
	)
	planRefused, applyRefused := res[0], res[1]

	assert.Equal(t, 1, racingJobs(a, b), "exactly one Runner Job")
	assert.Equal(t, 1, racingInProgressChecks("web", a, b), "exactly one running check")
	require.Len(t, dispatchedOperations(t, a.o), 1, "exactly one Operation record")

	switch {
	case planRefused == nil && applyRefused != nil:
		// The plan won. The apply is refused as running, or, if the
		// plan's admission made the Lock plan_stale and the apply
		// decided afterwards, as a stale plan.
		assert.Contains(t, []string{fmtRunning("diff"), stalePlanReason}, applyRefused.Output)
		assert.Contains(t, dispatchedOperations(t, a.o), "web:diff")
	case planRefused != nil && applyRefused == nil:
		assert.Equal(t, fmtRunning("apply"), planRefused.Output)
		assert.Contains(t, dispatchedOperations(t, a.o), "web:apply")
	default:
		t.Fatalf("exactly one must be admitted; plan refused: %v, apply refused: %v", planRefused != nil, applyRefused != nil)
	}
}

func fmtRunning(operation string) string {
	return "`" + operation + "` is already running for this project; try again once it finishes"
}

func TestTwoReplicasAdmission_PullRequestsRacingToPlanLeaveOneHolder(t *testing.T) {
	a, b := newRacingReplicas(t)
	prA, prB := testPR, testPR
	prA.Number, prB.Number = 42, 43

	res := race(
		func() *github.ProjectResult { return a.dispatch(prA, racingTarget("web", "diff")) },
		func() *github.ProjectResult { return b.dispatch(prB, racingTarget("web", "diff")) },
	)

	require.Equal(t, 1, racingJobs(a, b), "exactly one Runner Job")
	assert.Equal(t, 1, racingInProgressChecks("web", a, b), "exactly one running check")

	winner := 42
	refused := res[1]
	if res[0] != nil {
		winner = 43
		refused = res[0]
		require.Nil(t, res[1], "the other plan is admitted")
	} else {
		require.NotNil(t, res[1])
	}

	assert.False(t, refused.Success)
	assert.Equal(t, "locked by PR #"+strconv.Itoa(winner), refused.Output)
	require.NotNil(t, refused.BlockedBy)
	assert.Equal(t, winner, refused.BlockedBy.Number)

	status, err := a.o.locks.GetLockStatus(context.Background(), projectKey(testRepo.Owner, testRepo.Name, "web"))
	require.NoError(t, err)
	require.NotNil(t, status)
	assert.Equal(t, winner, status.PRNumber, "the winner holds the Lock")
	require.NotNil(t, status.Running)
	assert.Equal(t, "diff", status.Running.Operation)
	assert.Len(t, dispatchedOperations(t, a.o), 1)
}

func TestTwoReplicasAdmission_OtherProjectsProceedWhileAnApplyRuns(t *testing.T) {
	a, b := newRacingReplicas(t)
	racingSeedPlanReady(t, a, testPR, "web")
	require.Nil(t, a.dispatch(testPR, racingTarget("web", "apply")), "the apply is admitted")
	require.Equal(t, 1, racingJobs(a, b))

	// A command for both Projects through the other replica. Its fake
	// Runner reports a successful plan for api.
	bindFakeRunner(b.o)
	results := b.o.runCommand(t, context.Background(), b.client, testRepo, testPR, 1,
		[]Target{racingTarget("web", "diff"), racingTarget("api", "diff")})
	require.Len(t, results, 2)

	byProject := map[string]github.ProjectResult{}
	for _, r := range results {
		byProject[r.ProjectName] = r
	}
	web, api := byProject["web"], byProject["api"]
	assert.False(t, web.Success)
	assert.Equal(t, fmtRunning("apply"), web.Output, "web is refused as already running")
	assert.True(t, api.Success, "api is planned")
	assert.Equal(t, 1, b.jobs.createCount(), "one Job for api, none for web")
	assert.Equal(t, 1, a.jobs.createCount(), "web's only Job is the apply's")
}
