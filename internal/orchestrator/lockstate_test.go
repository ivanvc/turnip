package orchestrator

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/turnip-sh/turnip/internal/config"
	"github.com/turnip-sh/turnip/internal/github"
	"github.com/turnip-sh/turnip/internal/lock"
	"github.com/turnip-sh/turnip/internal/plugin"
	"github.com/turnip-sh/turnip/internal/rpc"
)

// Classification is where the orchestrator's half of the state machine
// lives: everything after it is the table, which internal/lock tests
// exhaustively.
func TestLockEventFor(t *testing.T) {
	changes := plugin.ChangeSummary{Change: 1}
	none := plugin.ChangeSummary{}

	for _, tc := range []struct {
		name      string
		tool      string
		operation string
		success   bool
		changes   plugin.ChangeSummary
		want      lock.Event
		wantPlan  bool
	}{
		{"plan with changes", "helmfile", "diff", true, changes, lock.EventPlanApplicable, true},
		{"plan with none, tool acts anyway", "helmfile", "diff", true, none, lock.EventPlanApplicable, true},
		{"plan with none, tool is inert", "pulumi", "preview", true, none, lock.EventPlanNothingToApply, false},
		{"plan with changes, inert tool", "pulumi", "preview", true, changes, lock.EventPlanApplicable, true},
		{"plan failed", "helmfile", "diff", false, none, lock.EventPlanFailed, false},
		{"apply succeeded", "helmfile", "apply", true, none, lock.EventMutatingSucceeded, false},
		{"apply failed", "helmfile", "apply", false, none, lock.EventMutatingFailed, false},
		{"sync succeeded", "helmfile", "sync", true, none, lock.EventMutatingSucceeded, false},
		// An unregistered tool is treated as mutating: a plan classification
		// could release a Lock for a Plugin turnip cannot identify.
		{"unregistered tool, success", "terraform", "plan", true, none, lock.EventMutatingSucceeded, false},
		{"unregistered tool, failure", "terraform", "plan", false, none, lock.EventMutatingFailed, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := &Orchestrator{plugins: testRegistry()}
			rec := &OperationRecord{
				Project:   config.Project{Name: "p", Tool: tc.tool},
				Operation: tc.operation,
				ExtraArgs: []string{"-l", "name=web"},
			}

			ev, planRec := o.lockEventFor(rec, tc.success, tc.changes, false, []byte("bytes"))

			assert.Equal(t, tc.want, ev)
			if !tc.wantPlan {
				assert.Nil(t, planRec, "only an applicable plan is recorded")
				return
			}
			require.NotNil(t, planRec)
			assert.Equal(t, []string{"-l", "name=web"}, planRec.Args,
				"the scope stored is the Operation's own, not the trigger line re-parsed")
		})
	}
}

// A plan whose counts were not reported is kept, whatever the tool does
// without changes; with its counts reported the same plan releases.
func TestLockEventFor_UnreportedPlanIsKept(t *testing.T) {
	// This tool does not act without changes (actsWithoutChanges unset),
	// so only the unreported flag can keep its zero-count plan.
	registry := PluginRegistry{"quiet": &fakePlugin{name: "quiet", operations: []string{"plan", "apply"}, planOperation: "plan", applyOperation: "apply"}}
	o := &Orchestrator{plugins: registry}
	rec := &OperationRecord{
		Project:   config.Project{Name: "p", Tool: "quiet"},
		Operation: "plan",
		ExtraArgs: []string{"-q"},
	}

	ev, planRec := o.lockEventFor(rec, true, plugin.ChangeSummary{}, true, []byte("bytes"))
	assert.Equal(t, lock.EventPlanApplicable, ev)
	require.NotNil(t, planRec, "the plan is recorded")
	assert.Equal(t, []byte("bytes"), planRec.Data)
	assert.Equal(t, []string{"-q"}, planRec.Args)
	assert.True(t, planRec.Unreported, "the replay must know the counts were not reported")

	// A plan with reported changes records them as reported.
	_, planRec = o.lockEventFor(rec, true, plugin.ChangeSummary{Change: 1}, false, nil)
	require.NotNil(t, planRec)
	assert.False(t, planRec.Unreported)

	ev, planRec = o.lockEventFor(rec, true, plugin.ChangeSummary{}, false, []byte("bytes"))
	assert.Equal(t, lock.EventPlanNothingToApply, ev, "reported zero counts still release")
	assert.Nil(t, planRec)

	ev, planRec = o.lockEventFor(rec, false, plugin.ChangeSummary{}, true, nil)
	assert.Equal(t, lock.EventPlanFailed, ev, "a failure is not kept on account of unreported counts")
	assert.Nil(t, planRec)
}

// Through HandleResult: an inert tool whose plan reports no counts keeps
// its Lock; the same tool reporting zero releases it.
func TestHandleResult_UnreportedPlanKeepsLockForInertTool(t *testing.T) {
	for _, tc := range []struct {
		name      string
		plugin    plugin.Plugin
		wantEvent lock.Event
	}{
		{"unreported plan", unreportingHelmfile{&fakePlugin{name: "pulumi", operations: []string{"preview", "up"}, planOperation: "preview", applyOperation: "up"}}, lock.EventPlanApplicable},
		{"reported zero plan", &fakePlugin{name: "pulumi", operations: []string{"preview", "up"}, planOperation: "preview", applyOperation: "up"}, lock.EventPlanNothingToApply},
	} {
		t.Run(tc.name, func(t *testing.T) {
			locks := &fakeLockManager{}
			o, _ := testResultOrchestrator(t, locks)
			o.plugins = PluginRegistry{"pulumi": tc.plugin}
			require.NoError(t, o.records.Create(context.Background(), &OperationRecord{
				OperationID: "op-1",
				ProjectKey:  "owner/repo/p",
				Project:     config.Project{Name: "p", Tool: "pulumi"},
				Owner:       "owner", Repo: "repo", PRNumber: 42,
				Operation:     "preview",
				StartDeadline: time.Now().Add(time.Hour).Unix(),
				CreatedAt:     time.Now(),
			}))

			require.NoError(t, o.HandleResult(context.Background(), "op-1", rpc.OperationResult{Success: true}))

			assert.Equal(t, []lock.Event{tc.wantEvent}, locks.appliedEvents())
		})
	}
}

// "pulumi" in testRegistry answers false, which is the only way to reach
// the release edge — Helmfile answers true because of sync.
func TestHandleResult_NoChangePlanReleasesOnlyForAnInertTool(t *testing.T) {
	for _, tc := range []struct {
		name        string
		tool        string
		operation   string
		wantEvent   lock.Event
		wantLocked  bool
		wantNoteHas string
	}{
		{"inert tool releases", "pulumi", "preview", lock.EventPlanNothingToApply, false, "nothing to apply"},
		{"helmfile keeps it, because sync acts anyway", "helmfile", "diff", lock.EventPlanApplicable, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			locks := &fakeLockManager{}
			o, _ := testResultOrchestrator(t, locks)
			rec := &OperationRecord{
				OperationID: "op-1",
				ProjectKey:  "owner/repo/p",
				Project:     config.Project{Name: "p", Tool: tc.tool},
				Owner:       "owner", Repo: "repo", PRNumber: 42,
				Operation:     tc.operation,
				StartDeadline: time.Now().Add(time.Hour).Unix(),
				CreatedAt:     time.Now(),
			}
			require.NoError(t, o.records.Create(context.Background(), rec))

			require.NoError(t, o.HandleResult(context.Background(), "op-1", rpc.OperationResult{Success: true}))

			assert.Equal(t, []lock.Event{tc.wantEvent}, locks.appliedEvents())
		})
	}
}

// The live defect this slice fixes: a timed-out Operation holds its Lock,
// and reportTimeout never said so — Locked defaulted to false, so the
// Project vanished from the footer and was never offered unlock.
func TestReportTimeout_ReportsTheLockAsHeld(t *testing.T) {
	for _, tc := range []struct {
		name      string
		operation string
		wantNote  bool
	}{
		{"a timed-out plan changes nothing but stays held", "diff", false},
		{"a timed-out apply also invalidates the plan", "apply", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			jobsClient := &fakeJobCreator{t: t}
			o, _ := testSweepOrchestrator(t, jobsClient)

			rec := sweepTestRecord("op-1", time.Now().Add(-time.Minute), false)
			rec.Operation = tc.operation
			require.NoError(t, o.records.Create(context.Background(), rec))

			r := finalizedResult(t, o, "op-1", func() {
				o.sweepOnce(context.Background())
			})
			assert.True(t, r.Locked,
				"a timed-out Operation leaves its Lock held, and the comment must say so")
			if tc.wantNote {
				assert.Contains(t, r.LockNote, "Re-plan",
					"a timed-out apply may still be running, so the plan is no longer usable")
			}
		})
	}
}

// The three sequences this slice was written for, end to end through
// executeOne's admission rather than through the table directly.
func TestAdmission_AStalePlanIsRefused(t *testing.T) {
	for _, tc := range []struct {
		name        string
		state       lock.LockState
		wantRefusal string
	}{
		{
			name:        "after a push superseded the plan",
			state:       lock.StatePlanStale,
			wantRefusal: "no longer valid",
		},
		{
			name:        "after a failed apply left infrastructure part-changed",
			state:       lock.StatePlanStale,
			wantRefusal: "Re-plan before retrying",
		},
		{
			name:        "when nothing was ever planned",
			state:       lock.StatePlanning,
			wantRefusal: "no plan recorded",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			locks := &fakeLockManager{
				getLockStatusFunc: func(ctx context.Context, projectKey string) (*lock.LockStatus, error) {
					return &lock.LockStatus{Locked: true, PRNumber: 42, State: tc.state}, nil
				},
			}
			o, _ := testResultOrchestrator(t, locks)
			o.plugins = testRegistry()

			res := o.runOne(t, context.Background(), &fakeExecuteClient{},
				github.Repository{Owner: "owner", Name: "repo"},
				github.PullRequest{Number: 42, HeadSHA: "abc"},
				1,
				Target{Project: config.Project{Name: "helm-a", Directory: "a", Tool: "helmfile"}, Operation: "apply"},
			)

			assert.False(t, res.Success)
			assert.Contains(t, res.Output, tc.wantRefusal)
			assert.Empty(t, locks.appliedEvents(),
				"a refused Operation must not move the Lock it was refused by")
		})
	}
}

// A Lock written before states existed must ask for a re-plan rather than
// be promoted to appliable — the single edge where a wrong default applies
// something nobody reviewed.
func TestAdmission_APreUpgradeLockIsRefused(t *testing.T) {
	locks := &fakeLockManager{
		getLockStatusFunc: func(ctx context.Context, projectKey string) (*lock.LockStatus, error) {
			// What GetLockStatus reports for a stored value with no state
			// field: DecodedState maps it to PlanStale.
			return &lock.LockStatus{Locked: true, PRNumber: 42, State: lock.LockData{}.DecodedState()}, nil
		},
	}
	o, _ := testResultOrchestrator(t, locks)
	o.plugins = testRegistry()

	res := o.runOne(t, context.Background(), &fakeExecuteClient{},
		github.Repository{Owner: "owner", Name: "repo"},
		github.PullRequest{Number: 42, HeadSHA: "abc"},
		1,
		Target{Project: config.Project{Name: "helm-a", Directory: "a", Tool: "helmfile"}, Operation: "apply"},
	)

	assert.False(t, res.Success)
	assert.Contains(t, res.Output, "no longer valid")
}

// Requirement 7.4: a transition that failed left the Lock where it was, so
// the comment must report it as held and say nothing. No happy-path row
// reaches this, and the tempting implementation — compose the message
// beside the decision, then perform it — is wrong in the one direction
// that matters.
func TestHandleResult_AFailedTransitionAnnouncesNothing(t *testing.T) {
	locks := &fakeLockManager{
		applyFunc: func(ctx context.Context, projectKey string, prNumber int, ev lock.Event, plan *lock.PlanRecord) (lock.Transition, error) {
			return lock.Transition{}, assert.AnError
		},
	}
	o, _ := testResultOrchestrator(t, locks)
	rec := &OperationRecord{
		OperationID: "op-1",
		ProjectKey:  "owner/repo/p",
		Project:     config.Project{Name: "p", Tool: "helmfile"},
		Owner:       "owner", Repo: "repo", PRNumber: 42,
		Operation:     "apply",
		StartDeadline: time.Now().Add(time.Hour).Unix(),
		CreatedAt:     time.Now(),
	}
	require.NoError(t, o.records.Create(context.Background(), rec))

	r := finalizedResult(t, o, "op-1", func() {
		require.NoError(t, o.HandleResult(context.Background(), "op-1", rpc.OperationResult{Success: true}))
	})
	assert.True(t, r.Locked, "a release that errored left the Lock held; say so")
	assert.Empty(t, r.LockNote, "and announce nothing, because nothing happened")
}

// The scope reported is the Operation's own, taken from the record the Job
// was built from rather than re-derived from the trigger line.
func TestHandleResult_ReportsTheScopeItRanWith(t *testing.T) {
	locks := &fakeLockManager{}
	o, _ := testResultOrchestrator(t, locks)
	rec := &OperationRecord{
		OperationID: "op-1",
		ProjectKey:  "owner/repo/p",
		Project:     config.Project{Name: "p", Tool: "helmfile"},
		Owner:       "owner", Repo: "repo", PRNumber: 42,
		Operation:     "diff",
		ExtraArgs:     []string{"-l", "name=api"},
		StartDeadline: time.Now().Add(time.Hour).Unix(),
		CreatedAt:     time.Now(),
	}
	require.NoError(t, o.records.Create(context.Background(), rec))

	r := finalizedResult(t, o, "op-1", func() {
		require.NoError(t, o.HandleResult(context.Background(), "op-1", rpc.OperationResult{Success: true}))
	})
	assert.Equal(t, []string{"-l", "name=api"}, r.ScopeArgs)
}
