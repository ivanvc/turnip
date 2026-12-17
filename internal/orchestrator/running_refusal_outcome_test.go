package orchestrator

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/turnip-sh/turnip/internal/rpc"
)

// A plan refused because an Operation runs at the refused plan's own
// commit records nothing: that Operation's result sets the Outcome. These
// tests run through the real lock manager, one per scenario of the
// merge-check delta of fix-running-refusal-outcome.

// refusalOutcomeTurnipRuns counts the aggregate check runs created or
// updated so far.
func refusalOutcomeTurnipRuns(client *sitesClient) int {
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

func refusalOutcomeCommentedPlan() Target {
	target := testHelmfileTarget()
	target.TriggeredBy = "alice"
	return target
}

func TestRunningRefusalOutcome_PlanCommentedWhileAnotherRunsAfterAnApply(t *testing.T) {
	jobsClient := &fakeJobCreator{t: t}
	o, _, client := concurrentOrchestrator(t, jobsClient)
	seedPlanReady(t, o)
	ctx := context.Background()

	// Apply the head's plan, so the Project is applied and turnip passed.
	require.Nil(t, o.dispatchOnly(ctx, client, testRepo, testPR, applyTarget()), "the apply is admitted")
	applyID := awaitOperation(t, o, "helm-a", "apply")
	require.NoError(t, o.HandleResult(ctx, applyID, rpc.OperationResult{Success: true, Output: "applied"}))
	applied := ProjectEntry{Outcome: OutcomeApplied, Operation: "apply"}
	require.Equal(t, applied, readSitesRecord(t, o).Projects["helm-a"], "the Project is applied on the head")

	// A new plan is admitted and left running on the same commit.
	require.Nil(t, o.dispatchOnly(ctx, client, testRepo, testPR, testHelmfileTarget()), "the plan is admitted")
	awaitOperation(t, o, "helm-a", "diff")
	before := readSitesRecord(t, o)
	turnipBefore := refusalOutcomeTurnipRuns(client)
	jobsBefore := jobsClient.createCount()

	refused := o.dispatchOnly(ctx, client, testRepo, testPR, refusalOutcomeCommentedPlan())

	require.NotNil(t, refused)
	assert.False(t, refused.Success)
	assert.Equal(t, "`diff` is already running for this project; try again once it finishes", refused.Output)
	assert.Equal(t, jobsBefore, jobsClient.createCount(), "no Runner Job for the refused plan")
	assert.Equal(t, turnipBefore, refusalOutcomeTurnipRuns(client), "the refusal creates or updates no turnip check run")
	assert.Equal(t, before, readSitesRecord(t, o), "the refusal leaves the record alone")
	assert.Equal(t, applied, readSitesRecord(t, o).Projects["helm-a"], "the entry still reads applied")
}

func TestRunningRefusalOutcome_PlanCommentedWhileTheHeadsApplyRuns(t *testing.T) {
	jobsClient := &fakeJobCreator{t: t}
	o, _, client := concurrentOrchestrator(t, jobsClient)
	seedPlanReady(t, o)
	before := seedSitesAwaitingApply(t, o)
	ctx := context.Background()

	require.Nil(t, o.dispatchOnly(ctx, client, testRepo, testPR, applyTarget()), "the apply is admitted")
	applyID := awaitOperation(t, o, "helm-a", "apply")

	refused := o.dispatchOnly(ctx, client, testRepo, testPR, refusalOutcomeCommentedPlan())

	require.NotNil(t, refused)
	assert.Equal(t, "`apply` is already running for this project; try again once it finishes", refused.Output)
	assert.Equal(t, before, readSitesRecord(t, o), "the entry is unchanged while the apply runs")

	require.NoError(t, o.HandleResult(ctx, applyID, rpc.OperationResult{Success: true, Output: "applied"}))

	entry := readSitesRecord(t, o).Projects["helm-a"]
	assert.Equal(t, OutcomeApplied, entry.Outcome, "the apply's result sets the entry")
	assert.Empty(t, entry.Running)
}

func TestRunningRefusalOutcome_RunningOperationNamesNoCommit(t *testing.T) {
	jobsClient := &fakeJobCreator{t: t}
	o, locks, client := concurrentOrchestrator(t, jobsClient)
	seedPlanReady(t, o)
	ctx := context.Background()

	// An apply admitted as a Lock written before the commit was recorded
	// would hold it: running, naming no commit.
	snapshot, err := locks.Snapshot(ctx, sitesKey)
	require.NoError(t, err)
	res, err := locks.AdmitMutating(ctx, sitesKey, testPR.Number, snapshot, testAdmission("apply"))
	require.NoError(t, err)
	require.True(t, res.Admitted)

	refused := o.dispatchOnly(ctx, client, testRepo, testPR, refusalOutcomeCommentedPlan())

	require.NotNil(t, refused)
	assert.Equal(t, "`apply` is already running for this project; try again once it finishes", refused.Output)
	entry := readSitesRecord(t, o).Projects["helm-a"]
	assert.Equal(t, ProjectEntry{Outcome: OutcomeNotPlanned, Operation: "diff", Running: "apply"}, entry)
	assert.Equal(t, "not planned, apply running", outcomeText(entry))
}
