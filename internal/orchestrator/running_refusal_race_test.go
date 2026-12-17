package orchestrator

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/turnip-sh/turnip/internal/github"
)

// refusalRaceTurnipRuns returns the turnip check runs the client has
// created and updated so far, in order.
func refusalRaceTurnipRuns(client *sitesClient) (created, updated []github.CheckRunOptions) {
	client.mu.Lock()
	defer client.mu.Unlock()
	for _, opts := range client.created {
		if opts.Name == aggregateCheckName {
			created = append(created, opts)
		}
	}
	for _, opts := range client.updated {
		if opts.Name == aggregateCheckName {
			updated = append(updated, opts)
		}
	}
	return created, updated
}

// refusalRaceLastState is the last state the turnip check was published in.
func refusalRaceLastState(created, updated []github.CheckRunOptions) github.CheckRunOptions {
	if len(updated) > 0 {
		return updated[len(updated)-1]
	}
	return created[len(created)-1]
}

// The running plan finishes first: the plan's Outcome is already in the
// head's record when a second plan, refused while the Lock still names
// the first as running, is handled. The refusal must neither replace the
// entry with "not planned" nor touch the turnip check.
func TestRunningRefusalRace_PlanOutcomeRecordedBeforeTheRefusal(t *testing.T) {
	jobsClient := &fakeJobCreator{t: t}
	o, _, client := concurrentOrchestrator(t, jobsClient)
	ctx := context.Background()

	require.Nil(t, o.dispatchOnly(ctx, client, testRepo, testPR, testHelmfileTarget()), "the plan is admitted")
	awaitOperation(t, o, "helm-a", "diff")

	ref := prRef{Owner: testRepo.Owner, Repo: testRepo.Name, PRNumber: testPR.Number, HeadSHA: testPR.HeadSHA}
	planned := ProjectEntry{Outcome: OutcomeNothingToApply, Operation: "diff"}
	require.NoError(t, o.recordOutcome(ctx, client, ref, "helm-a", planned), "the plan's result is recorded first")

	createdBefore, updatedBefore := refusalRaceTurnipRuns(client)
	require.NotEmpty(t, createdBefore, "the plan's Outcome publishes turnip")
	last := refusalRaceLastState(createdBefore, updatedBefore)
	require.Equal(t, "completed", last.Status)
	require.Equal(t, "success", last.Conclusion)

	commented := testHelmfileTarget()
	commented.TriggeredBy = "alice"
	refused := o.dispatchOnly(ctx, client, testRepo, testPR, commented)

	require.NotNil(t, refused)
	assert.False(t, refused.Success)
	assert.Equal(t, "`diff` is already running for this project; try again once it finishes", refused.Output)
	assert.Equal(t, 1, jobsClient.createCount(), "no Runner Job for the comment's plan")

	st, err := o.records.ReadPRStatus(ctx, ref)
	require.NoError(t, err)
	require.Contains(t, st.Projects, "helm-a")
	assert.Equal(t, planned, st.Projects["helm-a"], "the entry is still the plan's Outcome")
	assert.NotEqual(t, OutcomeNotPlanned, st.Projects["helm-a"].Outcome)
	assert.Empty(t, st.Projects["helm-a"].Running)

	createdAfter, updatedAfter := refusalRaceTurnipRuns(client)
	assert.Equal(t, createdBefore, createdAfter, "the refusal creates no turnip check run")
	assert.Equal(t, updatedBefore, updatedAfter, "the refusal updates no turnip check run")
	assert.Equal(t, last, refusalRaceLastState(createdAfter, updatedAfter), "turnip still shows the plan's Outcome")
}
