package orchestrator

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/turnip-sh/turnip/internal/github"
	"github.com/turnip-sh/turnip/internal/lock"
	"github.com/turnip-sh/turnip/internal/rpc"
)

// One Operation per Project at a time, through executeOne and the real
// lock manager on miniredis: admission names the running Operation in the
// same write as its record, and only that Operation's end clears it.

const sitesKey = "owner/repo/helm-a"

// concurrentOrchestrator is testOrchestrator with the real lock manager,
// writing and reading records as the Server's does. Its fake Runners never
// report, so an admitted Operation stays running until a test ends it.
func concurrentOrchestrator(t *testing.T, jobsClient *fakeJobCreator) (*Orchestrator, *lock.RedisLockManager, *sitesClient) {
	t.Helper()
	o, rc := testOrchestrator(t, nil, jobsClient)
	locks := lock.NewRedisLockManager(rc, testRecords)
	o.locks = locks
	client := newSitesClient()
	o.installationClient = func(int64) github.GitHubClient { return client }
	return o, locks, client
}

// seedPlanReady leaves testPR holding helm-a's Lock in plan_ready, with a
// plan record, nothing running and no Operation Record left behind.
func seedPlanReady(t *testing.T, o *Orchestrator) {
	t.Helper()
	ctx := context.Background()
	locks := o.locks
	a := testAdmission("diff")
	res, err := locks.AcquireForPlan(ctx, sitesKey, testPR.Number, "auto", a)
	require.NoError(t, err)
	require.True(t, res.Admitted)
	tr, err := locks.Apply(ctx, sitesKey, testPR.Number, a.Running.ID, lock.EventPlanApplicable, &lock.PlanRecord{
		Data:        []byte("plan-data"),
		ImageDigest: testImageDigest,
		Commit:      testPR.HeadSHA,
	})
	require.NoError(t, err)
	require.Equal(t, lock.StatePlanReady, tr.To)
	require.NoError(t, o.records.Delete(ctx, a.Running.ID))
}

func applyTarget() Target {
	target := testHelmfileTarget()
	target.Operation = "apply"
	target.TriggeredBy = "alice"
	return target
}

func lockStatus(t *testing.T, locks lock.LockManager) *lock.LockStatus {
	t.Helper()
	status, err := locks.GetLockStatus(context.Background(), sitesKey)
	require.NoError(t, err)
	require.NotNil(t, status)
	return status
}

func TestConcurrentOperations_PlanCommentedWhileTheAutomaticPlanRuns(t *testing.T) {
	jobsClient := &fakeJobCreator{t: t}
	o, _, client := concurrentOrchestrator(t, jobsClient)
	ctx := context.Background()

	require.Nil(t, o.dispatchOnly(ctx, client, testRepo, testPR, testHelmfileTarget()), "the automatic plan is admitted")

	ref := prRef{Owner: testRepo.Owner, Repo: testRepo.Name, PRNumber: testPR.Number, HeadSHA: testPR.HeadSHA}
	turnipRuns := func() int {
		client.mu.Lock()
		defer client.mu.Unlock()
		n := 0
		for _, opts := range client.created {
			if opts.Name == aggregateCheckName {
				n++
			}
		}
		for _, opts := range client.updated {
			if opts.Name == aggregateCheckName {
				n++
			}
		}
		return n
	}
	turnipBefore := turnipRuns()

	commented := testHelmfileTarget()
	commented.TriggeredBy = "alice"
	refused := o.dispatchOnly(ctx, client, testRepo, testPR, commented)

	require.NotNil(t, refused)
	assert.False(t, refused.Success)
	assert.Equal(t, "`diff` is already running for this project; try again once it finishes", refused.Output)
	assert.Equal(t, 1, jobsClient.createCount(), "no Runner Job for the comment's plan")

	id := awaitOperation(t, o, "helm-a", "diff")
	created, updated := client.projectChecks(commented)
	require.Len(t, created, 1, "the running plan's check is the only one on the commit")
	assert.Equal(t, "in_progress", created[0].Status)
	assert.Equal(t, testPR.HeadSHA, created[0].HeadSHA)
	assert.Empty(t, updated, "the refusal updates no check")
	assert.Equal(t, turnipBefore, turnipRuns(), "the refusal creates or updates no turnip check run")

	st, err := o.records.ReadPRStatus(ctx, ref)
	require.NoError(t, err)
	assert.NotContains(t, st.Projects, "helm-a", "the refusal leaves the Project's entry untouched while the plan runs")

	require.NoError(t, o.HandleResult(ctx, id, rpc.OperationResult{Success: true, Output: "plan output"}))

	st, err = o.records.ReadPRStatus(ctx, ref)
	require.NoError(t, err)
	require.Contains(t, st.Projects, "helm-a", "the plan's result sets the entry")
	assert.NotEqual(t, OutcomeNotPlanned, st.Projects["helm-a"].Outcome)
	assert.Empty(t, st.Projects["helm-a"].Running)

	created, updated = client.projectChecks(commented)
	assert.Len(t, created, 1, "delivering the result creates no second check")
	require.NotEmpty(t, updated, "the running plan's check is completed")
	last := updated[len(updated)-1]
	assert.Equal(t, "completed", last.Status)
	assert.Equal(t, created[0].Name, last.Name)
}

func TestConcurrentOperations_PushDuringAnApply(t *testing.T) {
	jobsClient := &fakeJobCreator{t: t}
	o, locks, client := concurrentOrchestrator(t, jobsClient)
	seedPlanReady(t, o)
	ctx := context.Background()

	require.Nil(t, o.dispatchOnly(ctx, client, testRepo, testPR, applyTarget()), "the apply is admitted")

	pushed := testPR
	pushed.HeadSHA = "def456"
	plan := testHelmfileTarget()
	refused := o.dispatchOnly(ctx, client, testRepo, pushed, plan)

	require.NotNil(t, refused)
	assert.Equal(t, "`apply` is already running for this project; try again once it finishes", refused.Output)
	assert.Equal(t, 1, jobsClient.createCount(), "only the apply's Runner Job")

	created, _ := client.projectChecks(plan)
	for _, c := range created {
		assert.NotEqual(t, "def456", c.HeadSHA, "the refused plan creates no check on the new head")
	}

	st, err := o.records.ReadPRStatus(ctx, prRef{Owner: testRepo.Owner, Repo: testRepo.Name, PRNumber: pushed.Number, HeadSHA: pushed.HeadSHA})
	require.NoError(t, err)
	entry := st.Projects["helm-a"]
	assert.Equal(t, ProjectEntry{Outcome: OutcomeNotPlanned, Operation: "diff", Running: "apply"}, entry)
	assert.Equal(t, "not planned, apply running", outcomeText(entry))

	status := lockStatus(t, locks)
	assert.Equal(t, lock.StatePlanReady, status.State, "the refused plan superseded nothing")
	require.NotNil(t, status.Running)
	assert.Equal(t, "apply", status.Running.Operation)
}

func TestConcurrentOperations_SecondApplyIsRefused(t *testing.T) {
	jobsClient := &fakeJobCreator{t: t}
	o, _, client := concurrentOrchestrator(t, jobsClient)
	seedPlanReady(t, o)
	before := seedSitesAwaitingApply(t, o)
	ctx := context.Background()

	require.Nil(t, o.dispatchOnly(ctx, client, testRepo, testPR, applyTarget()), "the first apply is admitted")
	refused := o.dispatchOnly(ctx, client, testRepo, testPR, applyTarget())

	require.NotNil(t, refused)
	assert.Equal(t, "`apply` is already running for this project; try again once it finishes", refused.Output)
	assert.Equal(t, 1, jobsClient.createCount(), "only the first apply runs")
	created, updated := client.projectChecks(applyTarget())
	assert.Len(t, created, 1, "the refused apply creates no check")
	assert.Empty(t, updated)
	assert.Equal(t, before, readSitesRecord(t, o), "a refused apply leaves the turnip record alone")
}

func TestConcurrentOperations_RefusedJobLeavesNothingRunning(t *testing.T) {
	for _, tc := range []struct {
		name   string
		seed   func(*testing.T, *Orchestrator)
		target Target
		state  lock.LockState
	}{
		{name: "plan", seed: func(*testing.T, *Orchestrator) {}, target: testHelmfileTarget(), state: lock.StatePlanning},
		{name: "apply", seed: seedPlanReady, target: applyTarget(), state: lock.StatePlanReady},
	} {
		t.Run(tc.name, func(t *testing.T) {
			jobsClient := &fakeJobCreator{t: t, createErr: errors.New("admission webhook denied the request")}
			o, locks, client := concurrentOrchestrator(t, jobsClient)
			tc.seed(t, o)
			ctx := context.Background()

			refused := o.dispatchOnly(ctx, client, testRepo, testPR, tc.target)
			require.NotNil(t, refused)
			assert.Contains(t, refused.Output, "creating job: admission webhook denied the request")

			status := lockStatus(t, locks)
			assert.True(t, status.Locked, "the Lock stays held")
			assert.Equal(t, tc.state, status.State, "in the state it was in")
			assert.Nil(t, status.Running, "the Lock names no running Operation")
			assert.Empty(t, operationKeys(t, o), "the record is deleted")

			jobsClient.createErr = nil
			assert.Nil(t, o.dispatchOnly(ctx, client, testRepo, testPR, tc.target), "a new command is admitted")
		})
	}
}

func TestConcurrentOperations_SweepAbandoningAnOperationLeavesNothingRunning(t *testing.T) {
	jobsClient := runningJob(t)
	o, locks, client := concurrentOrchestrator(t, jobsClient)
	ctx := context.Background()

	require.Nil(t, o.dispatchOnly(ctx, client, testRepo, testPR, testHelmfileTarget()))
	operationID := awaitOperation(t, o, "helm-a", "diff")
	require.NoError(t, o.records.mutate(ctx, operationID, func(rec *OperationRecord) {
		rec.Started = true
		rec.CreatedAt = time.Now().Add(-abandonAfter - time.Minute)
	}))

	r := finalizedResult(t, o, operationID, func() { o.sweepOnce(ctx) })

	assert.Equal(t, abandonedOutput, r.Output)
	assert.True(t, r.Locked, "the Lock is left held")
	status := lockStatus(t, locks)
	assert.True(t, status.Locked)
	assert.Equal(t, lock.StatePlanning, status.State, "in the state it was in")
	assert.Nil(t, status.Running, "the Lock names no running Operation")
	assert.Empty(t, operationKeys(t, o), "the record is deleted")

	assert.Nil(t, o.dispatchOnly(ctx, client, testRepo, testPR, testHelmfileTarget()), "a new command is admitted")
}

// A result from an Operation the Lock no longer names (its record expired
// and another was admitted) changes nothing, and still reaches the reader.
func TestConcurrentOperations_ResultFromAnotherOperationChangesNothing(t *testing.T) {
	jobsClient := &fakeJobCreator{t: t}
	o, locks, client := concurrentOrchestrator(t, jobsClient)
	ctx := context.Background()

	require.Nil(t, o.dispatchOnly(ctx, client, testRepo, testPR, testHelmfileTarget()))
	first := awaitOperation(t, o, "helm-a", "diff")
	rec, err := o.records.get(ctx, first)
	require.NoError(t, err)
	// The first record expires; a second plan is admitted over it.
	require.NoError(t, o.records.Delete(ctx, first))
	require.Nil(t, o.dispatchOnly(ctx, client, testRepo, testPR, testHelmfileTarget()))
	running := lockStatus(t, locks).Running
	require.NotNil(t, running)
	require.NotEqual(t, first, running.ID)

	// The first Operation's result arrives through a record put back as
	// it was, as a replica that read it before it expired would hold it.
	require.NoError(t, o.records.Create(ctx, rec))
	r := finalizedResult(t, o, first, func() {
		require.NoError(t, o.HandleResult(ctx, first, rpc.OperationResult{Success: false, Output: "plan failed"}))
	})

	assert.False(t, r.Success, "the result is still reported")
	status := lockStatus(t, locks)
	assert.Equal(t, lock.StatePlanning, status.State, "the failed plan released nothing")
	require.NotNil(t, status.Running)
	assert.Equal(t, running.ID, status.Running.ID, "the second plan still runs")
}

// The locking delta's "A push re-plans a matched Project": the re-plan's
// dispatch supersedes the stored plan, and an apply arriving while it runs
// is refused as already running, the admission table's earlier row,
// rather than as no longer valid.
func TestConcurrentOperations_ApplyDuringAReplanIsRefusedAsRunning(t *testing.T) {
	jobsClient := &fakeJobCreator{t: t}
	o, locks, client := concurrentOrchestrator(t, jobsClient)
	seedPlanReady(t, o)
	ctx := context.Background()

	pushed := testPR
	pushed.HeadSHA = "def456"
	require.Nil(t, o.dispatchOnly(ctx, client, testRepo, pushed, testHelmfileTarget()), "the re-plan is admitted")
	status := lockStatus(t, locks)
	require.Equal(t, lock.StatePlanStale, status.State, "the dispatch superseded the stored plan")

	refused := o.dispatchOnly(ctx, client, testRepo, pushed, applyTarget())
	require.NotNil(t, refused)
	assert.Equal(t, "`diff` is already running for this project; try again once it finishes", refused.Output)
	assert.Equal(t, 1, jobsClient.createCount(), "only the re-plan's Runner Job")
}
