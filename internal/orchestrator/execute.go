package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/turnip-sh/turnip/internal/config"
	"github.com/turnip-sh/turnip/internal/github"
	"github.com/turnip-sh/turnip/internal/jobs"
	"github.com/turnip-sh/turnip/internal/lock"
	"github.com/turnip-sh/turnip/internal/metrics"
)

func projectKey(owner, repo, project string) string {
	return fmt.Sprintf("%s/%s/%s", owner, repo, project)
}

// executeOne runs the Lock → check run → Job flow for one Target
// (Requirements 6, 7, 9) as part of command of trigger triggerID, and ends
// when the Job is created. It returns nil then: the Operation Record names
// the trigger and the command, and whichever replica finalizes the
// Operation completes the Project in its trigger. It returns the Project's
// refusal when no Job was created, which the caller completes instead. So
// each Project is completed exactly once, by one side or the other.
//
// scope is shared by every Project of the command, so what they all need
// from GitHub (the base branch's tip, the configuration at a plan's
// commit) is read once for the command.
func (o *Orchestrator) executeOne(ctx context.Context, client github.GitHubClient, repo github.Repository, pr github.PullRequest, installationID int64, triggerID string, command int, scope *commandScope, t Target) (refused *github.ProjectResult) {
	// A dispatched Operation's duration is observed when it is finalized,
	// from its record's creation time. A refusal ends here, so it is
	// observed here.
	start := time.Now()
	defer func() {
		if refused != nil {
			metrics.ObserveOperationDuration(t.Project.Tool, t.Operation, time.Since(start))
		}
	}()

	// Every event below concerns this one Target, so its identity is
	// attached once rather than repeated (and left to drift) per call.
	log := slog.With(
		"owner", repo.Owner,
		"repo", repo.Name,
		"pr_number", pr.Number,
		"project", t.Project.Name,
		"operation", t.Operation,
	)
	// The check run's ID is declared ahead of reject so the closure sees a
	// Project_Check that already exists: a refusal after it was created
	// must complete it rather than leave it in progress (check-run-refusals
	// Requirement 4.4). Zero until then, and zero if creating it failed.
	var (
		checkRunID  int64
		checkRunErr error
	)

	// The reason is what the pull request comment shows. Logged as well,
	// because some of these are infrastructure failures (Redis, the
	// Kubernetes API) that otherwise reach only the comment.
	//
	// A refused plan also leaves the Project unplanned on this commit, and
	// the pull request's record has to say so, or the aggregate check could
	// pass without it (aggregate-check-run Requirement 4.4). A refused
	// Mutating_Operation ran nothing and changes nothing (4.7). Neither
	// applies once the Job exists: from then on the Operation's outcome is
	// HandleResult's or the sweep's to record, and nothing here refuses it.
	reject := func(r refusal) *github.ProjectResult {
		log.WarnContext(ctx, "operation rejected", "reason", r.reason)
		rejected := rejectedResult(t, r.reason)
		p, ok := o.plugins[t.Project.Tool]
		isPlan := ok && t.Operation == p.GetPlanOperation()
		// A running check that could not be created is already noted by the
		// deferred appendCheckRunNote; trying again here would only note the
		// same missing check twice.
		if checkRunErr == nil {
			action, err := o.refusalCheck(ctx, client, repo, pr, t, isPlan, checkRunID, r)
			rejected = appendCheckRunNote(rejected, action, err)
		}
		// The exception: a plan refused because an Operation is running on
		// this same commit records nothing. That Operation's result sets
		// the Project's Outcome, and a refusal written after it would
		// replace the Outcome with "not planned". An empty commit (a Lock
		// that names none) records as usual.
		ownCommit := r.kind == refusalRunning && r.runningCommit != "" && r.runningCommit == pr.HeadSHA
		if isPlan && !ownCommit {
			ref := prRef{Owner: repo.Owner, Repo: repo.Name, PRNumber: pr.Number, HeadSHA: pr.HeadSHA}
			if err := o.recordOutcome(ctx, client, ref, t.Project.Name, refusalEntry(t, r)); err != nil {
				log.ErrorContext(ctx, "recording refused plan for the aggregate check", "error", err)
				rejected = appendAggregateNote(rejected, err)
			}
		}
		return &rejected
	}

	// Every Target has a Plugin: Targets come only from a turnip.yaml that
	// config.Parse validated against these same tool names, or from a
	// comment whose selection already looked the Plugin up. A miss is a bug
	// in turnip, not something the author can fix, so it is reported as one
	// rather than refused like a user's mistake: no check run, and nothing
	// recorded against the Project.
	p, ok := o.plugins[t.Project.Tool]
	if !ok {
		log.ErrorContext(ctx, "no plugin registered for a target's tool", "tool", t.Project.Tool)
		rejected := rejectedResult(t, fmt.Sprintf("internal error: no plugin is registered for tool %q", t.Project.Tool))
		return &rejected
	}

	isPlan := t.Operation == p.GetPlanOperation()
	key := projectKey(repo.Owner, repo.Name, t.Project.Name)

	// Only the plan chooses a scope, because it is the only Operation whose
	// output a human reviews. Everything else inherits the scope recorded on
	// the Lock, so arguments of its own could only contradict what was
	// reviewed.
	//
	// Keyed off !isPlan rather than a list of operation names, so an
	// Operation a future Plugin adds is covered without anyone remembering
	// to add it here. Refused before the Lock is touched, alongside the
	// ServiceAccount and submodule refusals above and for the same reason:
	// an Operation that was never going to run should leave no Lock, no
	// check run and no Job behind.
	//
	// Refused rather than ignored: a silently discarded argument is
	// indistinguishable from an honored one until the infrastructure
	// changes, by which point the author's belief about what they applied
	// is wrong with nothing on the page to correct it.
	if !isPlan && len(t.ExtraArgs) > 0 {
		return reject(refusal{reason: fmt.Sprintf(
			"%q does not accept arguments (got %s); it replays the scope the plan recorded. Pass arguments to %q instead.",
			t.Operation, strings.Join(t.ExtraArgs, " "), p.GetPlanOperation(),
		)})
	}

	var (
		planData []byte
		// recordedDigest is the image digest the plan ran, which every
		// Mutating_Operation runs in place of re-resolving the Tag_Spec.
		recordedDigest string
	)
	// runningTitle is what the Project_Check says while this Operation
	// runs. A plan says its scope; everything else says what it is about to
	// change, from the plan it replays (check-run-titles Requirement 3).
	title := runningTitle(t.ExtraArgs)
	// execArgs is what actually reaches the tool: the trigger's own
	// arguments for a plan, and the scope the plan recorded for everything
	// else. The refusal above is what makes this unambiguous — for a
	// non-plan Operation t.ExtraArgs is necessarily empty, so there is
	// exactly one candidate.
	execArgs := t.ExtraArgs

	// The Operation exists before it is admitted: admission writes its
	// record in the same compare-and-set that names it as the Lock's
	// running Operation, so the Lock never names an Operation without a
	// record. Everything but the check run and the Job is known by then.
	operationID := uuid.NewString()
	// run is what the Operation runs at: set below before admission, from
	// the head for a plan and from the recorded plan for anything else.
	var run pinnedRun
	admission := func(at pinnedRun, args []string) (lock.Admission, error) {
		// Resolved here, where the Project, the commit and the submodule
		// mode are all in hand, and consumed when the Runner fetches. The
		// credential itself is minted then, not now, so it is not live
		// through queueing, scheduling and image pulls (Requirement 2.4).
		tokenRepositories := o.tokenScopeFor(ctx, client, repo, at.commit, at.submodules).Repositories
		rec := &OperationRecord{
			OperationID:       operationID,
			ProjectKey:        key,
			Project:           at.project,
			Owner:             repo.Owner,
			Repo:              repo.Name,
			RepositoryID:      repo.ID,
			InstallationID:    installationID,
			PRNumber:          pr.Number,
			HeadSHA:           pr.HeadSHA,
			Commit:            at.commit,
			BaseCommit:        at.baseCommit,
			Operation:         t.Operation,
			ExtraArgs:         args,
			TokenRepositories: tokenRepositories,
			TriggeredBy:       t.TriggeredBy,
			TriggerID:         triggerID,
			CommandIndex:      command,
			StartDeadline:     time.Now().Add(o.startTimeout).Unix(),
			CreatedAt:         time.Now(),
		}
		payload, err := json.Marshal(rec)
		if err != nil {
			return lock.Admission{}, fmt.Errorf("marshaling operation record %q: %w", operationID, err)
		}
		return lock.Admission{
			Running: lock.RunningOperation{ID: operationID, Operation: t.Operation, Commit: at.commit},
			Record:  payload,
		}, nil
	}

	if isPlan {
		// A plan runs at the head, as the head's configuration declares
		// the Project. The overrides are resolved before any Lock is
		// acquired: a refused one must not leave a Lock held for an
		// Operation that never runs.
		var r *refusal
		if run, r = o.pinRun(t.Project, t.Clone); r != nil {
			return reject(*r)
		}
		run.commit = pr.HeadSHA
		// The base branch's tip, read once for the command and before the
		// Lock, so a plan that cannot say what it merges takes nothing.
		base, err := scope.baseCommit(ctx, client, repo, pr.BaseRef)
		if err != nil {
			return reject(refusal{
				kind:   refusalInfrastructure,
				reason: fmt.Sprintf("reading base branch %s: %v", pr.BaseRef, err),
				title:  baseNotReadTitle(),
			})
		}
		run.baseCommit = base
		a, err := admission(run, execArgs)
		if err != nil {
			return reject(recordRefusal(err))
		}
		// AcquireForPlan applies the dispatch edge in the same evaluation
		// as the acquisition, so a Lock is never observable as acquired
		// for a new plan while still reporting its old one as appliable.
		//
		// The transition is deliberately not reported to the reader here.
		// This Operation's own result is about to say what the new plan
		// found, and "your previous plan was superseded" immediately above
		// the plan that superseded it is noise. The case where it matters
		// — the re-plan failing, leaving nothing usable — is announced by
		// that failure instead.
		admitted, err := o.locks.AcquireForPlan(ctx, key, pr.Number, t.TriggeredBy, a)
		if err != nil {
			metrics.LockAttempt("rejected")
			o.endUnknownAdmission(ctx, key, pr.Number, a.Running.ID)
			return reject(refusal{
				kind:   refusalInfrastructure,
				reason: fmt.Sprintf("acquiring lock: %v", err),
				title:  lockNotAcquiredTitle(),
			})
		}
		if !admitted.Admitted {
			metrics.LockAttempt("rejected")
			if admitted.Running != nil {
				return reject(runningRefusal(*admitted.Running))
			}
			if admitted.HeldBy == 0 {
				// The holder could not be determined, so the message says
				// the Project is locked without inventing a reference.
				return reject(refusal{kind: refusalLockWait, reason: "locked by another PR"})
			}
			rejected := reject(refusal{
				kind:      refusalLockWait,
				reason:    fmt.Sprintf("locked by PR #%d", admitted.HeldBy),
				blockedBy: admitted.HeldBy,
			})
			// The comment names the holder as #N, which GitHub links.
			rejected.BlockedBy = &github.BlockingPullRequest{Number: admitted.HeldBy}
			return rejected
		}
		metrics.LockAttempt("acquired")
	} else {
		// A mutating Operation runs at its plan's commits, as the
		// configuration at the plan's commit declares the Project: the
		// head's, already parsed into the Target, when they are the same.
		// Which Projects the command selected stays the head's decision.
		pin := func(plan *lock.PlanRecord) (lock.Admission, *refusal) {
			project, clone := t.Project, t.Clone
			if plan.Commit != pr.HeadSHA {
				var err error
				project, clone, err = scope.projectAt(ctx, client, repo, plan.Commit, t.Project.Name, o.catalog)
				if err != nil {
					return lock.Admission{}, &refusal{reason: fmt.Sprintf("reading the configuration at %s: %v", shortCommit(plan.Commit), err)}
				}
			}
			var r *refusal
			if run, r = o.pinRun(project, clone); r != nil {
				return lock.Admission{}, r
			}
			run.commit, run.baseCommit = plan.Commit, plan.BaseCommit
			a, err := admission(run, plan.Args)
			if err != nil {
				r := recordRefusal(err)
				return lock.Admission{}, &r
			}
			return a, nil
		}
		plan, r := o.admitMutating(ctx, key, pr.Number, pin)
		if r != nil {
			return reject(*r)
		}
		planData = plan.Data
		execArgs = plan.Args
		recordedDigest = plan.ImageDigest
		planCounts := changeCounts(plan.Summary)
		planCounts.Unreported = plan.Unreported
		title = runningRecordedPlanTitle(planCounts, plan.Args)
	}

	// From here the Operation is admitted: the Lock names it as running
	// and its record exists. A refusal from now on must end it, or the
	// Project would count as running until the record expired.
	rejectAdmitted := func(r refusal) *github.ProjectResult {
		o.endAdmitted(ctx, key, pr.Number, operationID)
		return reject(r)
	}

	// checkRunErr is deliberately its own variable, not the shared err:
	// the deferred closure below reads it after every later statement has
	// run, and `token, err := ...` / `job, err := ...` reassign err in
	// this same scope — so closing over err would report whatever the
	// last operation left behind (nil, on the success path) instead of
	// this failure.
	checkRunID, checkRunErr = client.CreateCheckRun(ctx, repo.Owner, repo.Name, github.CheckRunOptions{
		Name:    checkRunName(t.Project.Name, t.Operation),
		HeadSHA: run.commit,
		Status:  "in_progress",
		Title:   title,
		Summary: fmt.Sprintf("Running `%s` for project `%s`.", t.Operation, t.Project.Name),
	})
	if checkRunErr != nil {
		// Soft failure (Decision 3): the Operation still runs.
		// checkRunID stays 0, so later UpdateCheckRun calls for this
		// Target are skipped.
		slog.ErrorContext(ctx, "creating check run", "owner", repo.Owner, "repo", repo.Name, "pr_number", pr.Number, "project", t.Project.Name, "error", checkRunErr)
	}
	// ...but it is not silent. Whatever reaches the pull request for this
	// Project carries a note saying the check run is missing and why: a
	// refusal below gets it here, and the Runner's own result gets it at
	// finalization, from the error kept in the Operation Record. Without it
	// the PR shows a result comment and simply no check run, with the reason
	// reachable only from the Server's log.
	defer func() {
		if refused != nil {
			*refused = appendCheckRunNote(*refused, checkCreate, checkRunErr)
		}
	}()

	checkRunErrText := ""
	if checkRunErr != nil {
		checkRunErrText = checkRunErr.Error()
	}
	// Added to the record admission wrote, with its expiry kept, as the
	// Job's name is below.
	if err := o.records.SetCheckRun(ctx, operationID, checkRunID, checkRunErrText); err != nil {
		return rejectAdmitted(refusal{
			kind:   refusalInfrastructure,
			reason: fmt.Sprintf("updating operation record: %v", err),
			title:  recordNotSavedTitle(),
		})
	}

	imageRef, pullAlways := jobImage(run.project, isPlan, recordedDigest)
	build := o.buildJob
	if build == nil {
		build = jobs.BuildJob
	}
	job, err := build(run.project, jobs.OperationParams{
		OperationID:    operationID,
		Operation:      t.Operation,
		RepoURL:        repo.URL,
		CommitSHA:      run.commit,
		BaseCommit:     run.baseCommit,
		ServerAddr:     o.runnerServerAddr,
		ExtraArgs:      execArgs,
		PlanData:       planData,
		RunnerImage:    o.runnerImage,
		IdleTimeout:    o.runnerIdleTimeout,
		Deadline:       o.runnerDeadline,
		ServiceAccount: run.serviceAccount,
		Submodules:     run.submodules,
		Provisioning:   jobProvisioning(run.project, p.Provisioning()),
		ImageRef:       imageRef,
		PullAlways:     pullAlways,
		// The webhook's repository, never anything read from turnip.yaml or
		// the pull request: it alone names the Secret the Pod mounts keys
		// from. A zero id with keys listed fails the build, refusing the
		// Operation below.
		RepositoryID: repo.ID,
	})
	if err != nil {
		return rejectAdmitted(refusal{
			kind:   refusalInfrastructure,
			reason: fmt.Sprintf("building job: %v", err),
			title:  jobNotBuiltTitle(),
		})
	}

	created, err := o.jobs.Create(ctx, job)
	if err != nil {
		return rejectAdmitted(refusal{
			kind:   refusalInfrastructure,
			reason: fmt.Sprintf("creating job: %v", err),
			title:  jobNotCreatedTitle(),
		})
	}
	log.InfoContext(ctx, "runner job created", "operation_id", operationID, "job", created.Name)
	if err := o.records.SetJobName(ctx, operationID, created.Name); err != nil {
		slog.ErrorContext(ctx, "recording job name for operation", "operation_id", operationID, "error", err)
	}
	// The Job exists, so this Project is no longer the dispatcher's to
	// complete: HandleResult or the sweep finalizes the Operation and
	// completes the Project in its trigger.
	return nil
}

// pinnedRun is what an admitted Operation runs at: the commit it checks
// out, the base branch commit merged into it, the Project as the
// configuration at that commit declares it, and the overrides resolved
// from that configuration. The record, the check, the Job and the Outcome
// all read it, so none of them can disagree about where the Operation ran.
type pinnedRun struct {
	project        config.Project
	serviceAccount string
	submodules     string
	commit         string
	baseCommit     string
}

// pinRun resolves project's overrides, refusing one the Server does not
// permit.
func (o *Orchestrator) pinRun(project config.Project, clone config.CloneSpec) (pinnedRun, *refusal) {
	serviceAccount, err := resolveServiceAccount(project, o.runnerServiceAccount, o.allowedOverrides)
	if err != nil {
		r := overrideRefusal(err)
		return pinnedRun{}, &r
	}
	// Repository-scoped rather than per-Project, but resolved in the same
	// place and for the same reason.
	submodules, err := resolveSubmodules(clone, o.cloneSubmodules, o.allowedOverrides)
	if err != nil {
		r := overrideRefusal(err)
		return pinnedRun{}, &r
	}
	return pinnedRun{project: project, serviceAccount: serviceAccount, submodules: submodules}, nil
}

// refusalKind is what a refusal means for the Project_Check and the
// Pull_Request_Record. Each call site states it; nothing infers it from the
// reason's text, which is written for people and reworded freely.
type refusalKind int

const (
	refusalOther refusalKind = iota // no check; today's behavior
	refusalLockWait
	refusalConfiguration
	refusalInfrastructure
	refusalRunning
)

type refusal struct {
	kind      refusalKind
	reason    string // what the comment shows, as today
	blockedBy int    // Lock_Wait: the holder's PR number, 0 when unknown
	setting   string // Configuration_Refusal: "runner.serviceAccount", …
	title     string // Infrastructure_Error: its Title, from titles.go
	running   string // refusalRunning: the running Operation's name
	// refusalRunning: the commit the running Operation's Outcome is
	// recorded on, empty when the Lock names none.
	runningCommit string
}

// overrideRefusal classifies a refused override by its error type. Both
// resolvers return only their "not permitted" error, so anything else is
// left as other rather than guessed at. The setting is the same constant
// TURNIP_ALLOWED_OVERRIDES is parsed against, so the Title and the fix
// spell it the same way.
func overrideRefusal(err error) refusal {
	r := refusal{reason: err.Error()}
	var serviceAccount *ServiceAccountNotPermittedError
	var submodules *SubmodulesNotPermittedError
	switch {
	case errors.As(err, &serviceAccount):
		r.kind, r.setting = refusalConfiguration, overrideServiceAccount
	case errors.As(err, &submodules):
		r.kind, r.setting = refusalConfiguration, overrideCloneSubmodules
	}
	return r
}

// refusalEntry is what a refused plan leaves in the Pull_Request_Record.
// Only a Configuration_Refusal is the author's to fix, so only it is
// recorded as refused; a Lock_Wait or turnip's own failure leaves the
// Project not planned, which keeps the aggregate check in progress.
func refusalEntry(t Target, r refusal) ProjectEntry {
	entry := ProjectEntry{Outcome: OutcomeNotPlanned, Operation: t.Operation}
	switch r.kind {
	case refusalLockWait:
		entry.BlockedBy = r.blockedBy
	case refusalRunning:
		entry.Running = r.running
	case refusalConfiguration:
		entry.Outcome, entry.Setting = OutcomeRefused, r.setting
	}
	return entry
}

// refusalCheck makes the Project_Check say what the refusal was. A plan
// refused before its check existed gets one created for it, queued for a
// Lock_Wait and failed for a Configuration_Refusal or turnip's own failure,
// because nothing else would put the refusal in the checks list. A plan
// refused because an Operation is already running gets none (see the case
// below). A check that already exists is completed as failed for any
// Operation and any kind: leaving it in progress would claim a run that is
// not happening (check-run-refusals Requirement 4.4). The
// kind only chooses its Title there, so a refusal added later that forgets
// to pick one still cannot leave the check stuck.
//
// It returns the call it made, so a failure can be noted as a check that
// could not be created or one that could not be completed.
//
// The summary carries the full reason, as the comment does: GitHub rejects
// check-run output without one, and for a refused override it holds the
// instruction to permit it in TURNIP_ALLOWED_OVERRIDES.
func (o *Orchestrator) refusalCheck(ctx context.Context, client github.GitHubClient, repo github.Repository, pr github.PullRequest, t Target, isPlan bool, checkRunID int64, r refusal) (checkAction, error) {
	opts := github.CheckRunOptions{
		Name:    checkRunName(t.Project.Name, t.Operation),
		Summary: r.reason,
	}

	if checkRunID != 0 {
		// Never requeued, even for a Lock_Wait: GitHub does not document a
		// check moving from in progress back to queued (design Decision 1).
		opts.Status, opts.Conclusion = "completed", "failure"
		switch {
		case r.title != "":
			opts.Title = r.title
		case r.kind == refusalConfiguration:
			opts.Title = notPermittedTitle(r.setting)
		default:
			opts.Title = notStartedTitle()
		}
		if err := client.UpdateCheckRun(ctx, repo.Owner, repo.Name, checkRunID, opts); err != nil {
			slog.ErrorContext(ctx, "completing check run for refused operation", "owner", repo.Owner, "repo", repo.Name, "pr_number", pr.Number, "project", t.Project.Name, "error", err)
			return checkComplete, err
		}
		return checkComplete, nil
	}

	switch r.kind {
	case refusalLockWait:
		opts.Status, opts.Title = "queued", lockWaitTitle(r.blockedBy)
	case refusalRunning:
		// No check: on the running Operation's commit, one of the same name
		// would hide that Operation's own, since GitHub shows the most recent
		// check run of a name. The comment row and the turnip record carry
		// the refusal.
		return checkCreate, nil
	case refusalConfiguration:
		opts.Status, opts.Conclusion, opts.Title = "completed", "failure", notPermittedTitle(r.setting)
	case refusalInfrastructure:
		opts.Status, opts.Conclusion, opts.Title = "completed", "failure", r.title
	default:
		return checkCreate, nil
	}

	// A refused Mutating_Operation ran nothing and changed nothing, so it
	// gets no check of its own (aggregate-check-run Requirement 4.7).
	if !isPlan {
		return checkCreate, nil
	}
	opts.HeadSHA = pr.HeadSHA
	if _, err := client.CreateCheckRun(ctx, repo.Owner, repo.Name, opts); err != nil {
		slog.ErrorContext(ctx, "creating check run for refused plan", "owner", repo.Owner, "repo", repo.Name, "pr_number", pr.Number, "project", t.Project.Name, "error", err)
		return checkCreate, err
	}
	return checkCreate, nil
}

// endAdmitted ends an Operation refused after its admission, with no Lock
// event: the Lock's state is left as it is and it stops naming the
// Operation as running, then the record goes. In that order, so the Lock
// never names an Operation whose record is gone while it still could be
// read as running. Both are best effort: a failure leaves the record to
// expire (OperationTTL), and the Operation stops counting as running then.
func (o *Orchestrator) endAdmitted(ctx context.Context, projectKey string, prNumber int, operationID string) {
	if _, err := o.locks.EndOperation(ctx, projectKey, prNumber, operationID); err != nil {
		slog.ErrorContext(ctx, "ending refused operation", "operation_id", operationID, "lock_key", projectKey, "error", err)
	}
	if err := o.records.Delete(ctx, operationID); err != nil {
		slog.ErrorContext(ctx, "deleting operation record", "operation_id", operationID, "error", err)
	}
}

// endUnknownAdmission ends an Operation whose admission failed with an
// error, since an error does not say whether the admission script ran: if
// it did, the Lock names the Operation and its record exists, with no
// check or Job behind them. Ending it is a no-op when it was never
// admitted, so the lock manager's "not running" answer is expected here.
func (o *Orchestrator) endUnknownAdmission(ctx context.Context, projectKey string, prNumber int, operationID string) {
	if _, err := o.locks.EndOperation(ctx, projectKey, prNumber, operationID); err != nil && !errors.Is(err, lock.ErrNotRunningOperation) {
		slog.WarnContext(ctx, "ending an operation whose admission failed", "operation_id", operationID, "lock_key", projectKey, "error", err)
	}
	if err := o.records.Delete(ctx, operationID); err != nil {
		slog.WarnContext(ctx, "deleting the record of an operation whose admission failed", "operation_id", operationID, "error", err)
	}
}

// maxAdmitAttempts bounds how many times a mutating command snapshots the
// Lock again after it moved between the snapshot and the admission, as the
// lock package bounds its own compare-and-set loops.
const maxAdmitAttempts = 5

// admitMutating admits a mutating Operation over a snapshot of the Lock,
// refusing it with the first condition of the admission table that holds.
// pin builds what the admission writes from the recorded plan, reading the
// configuration at its commit, or refuses. It returns the plan the
// Operation replays, or the refusal.
func (o *Orchestrator) admitMutating(ctx context.Context, key string, prNumber int, pin func(plan *lock.PlanRecord) (lock.Admission, *refusal)) (*lock.PlanRecord, *refusal) {
	refuse := func(reason string) (*lock.PlanRecord, *refusal) {
		return nil, &refusal{reason: reason}
	}
	var moved error
	for range maxAdmitAttempts {
		s, err := o.locks.Snapshot(ctx, key)
		if err != nil {
			return refuse(fmt.Sprintf("reading lock: %v", err))
		}
		// In the table's order. "Nothing was ever recorded" and "what was
		// recorded is no longer true" are worded apart on purpose: only
		// the second tells the author that something happened.
		switch {
		case s == nil || s.Status.PRNumber != prNumber:
			return refuse(noLockReason)
		case s.Running != nil:
			r := runningRefusal(*s.Running)
			return nil, &r
		case s.Status.State == lock.StatePlanStale:
			return refuse(stalePlanReason)
		case s.Status.State != lock.StatePlanReady || s.Plan == nil:
			// Every mutating Operation replays the recorded plan, not just
			// the apply: a sync that ran unscoped after a scoped diff would
			// change more than anyone reviewed.
			return refuse(noPlanReason)
		case s.Plan.ImageDigest == "":
			// Without the digest the plan ran, the only image left to run
			// is the Tag_Spec resolved again, which may no longer be what
			// was reviewed.
			return refuse("the image this plan ran could not be recorded; re-plan")
		}

		a, r := pin(s.Plan)
		if r != nil {
			return nil, r
		}
		res, err := o.locks.AdmitMutating(ctx, key, prNumber, s, a)
		if errors.Is(err, lock.ErrLockMoved) {
			// Another writer moved the Lock since the snapshot: decide
			// again from what it holds now.
			moved = err
			continue
		}
		if err != nil {
			o.endUnknownAdmission(ctx, key, prNumber, a.Running.ID)
			return refuse(fmt.Sprintf("reading lock: %v", err))
		}
		if !res.Admitted {
			// The snapshot was decided above, so this is the lock
			// manager's own re-check disagreeing; refused as it says.
			switch {
			case res.Running != nil:
				r := runningRefusal(*res.Running)
				return nil, &r
			case res.HeldBy != 0:
				return refuse(noLockReason)
			default:
				return refuse(noPlanReason)
			}
		}
		return s.Plan, nil
	}
	return refuse(fmt.Sprintf("reading lock: %v", moved))
}

// The admission table's reasons that more than one place gives.
const (
	noLockReason    = "no lock (or a different PR's lock) is held; a new plan is required"
	stalePlanReason = "the recorded plan is no longer valid: a new commit, a failed plan, or an operation that did not complete has superseded it. Re-plan before retrying."
	noPlanReason    = "no plan recorded; a new plan is required"
)

// runningRefusal refuses an Operation because running, the Operation the
// Lock names, is running for the same Project. It keeps running's commit,
// so a refused plan can tell whether it was refused on that commit.
func runningRefusal(running lock.RunningOperation) refusal {
	return refusal{
		kind:          refusalRunning,
		reason:        fmt.Sprintf("`%s` is already running for this project; try again once it finishes", running.Operation),
		running:       running.Operation,
		runningCommit: running.Commit,
	}
}

// recordRefusal refuses an Operation whose record could not be built.
func recordRefusal(err error) refusal {
	return refusal{
		kind:   refusalInfrastructure,
		reason: fmt.Sprintf("creating operation record: %v", err),
		title:  recordNotSavedTitle(),
	}
}

// checkAction is the check-run call that failed, which decides what the
// note tells the reader the failure left behind.
type checkAction string

const (
	// checkCreate: the check never existed, so it is missing.
	checkCreate checkAction = "created"
	// checkComplete: the check exists and was left in progress.
	checkComplete checkAction = "completed"
)

// appendCheckRunNote adds a short note to a result's Output when this
// Target's check run couldn't be created or completed. Either failure is
// otherwise invisible on the pull request: the result comment says
// nothing about it, and the underlying GitHub error reaches only the
// Server log (Requirement 9.5). The note says which call failed, because
// a missing check and one stuck in progress (which can block a merge)
// call for different reactions.
func appendCheckRunNote(result github.ProjectResult, action checkAction, err error) github.ProjectResult {
	if err == nil {
		return result
	}
	consequence := "only its entry in the PR's checks tab is missing."
	if action == checkComplete {
		consequence = "but its check stays in progress in the PR's checks tab until the operation runs again."
	}
	joiner := "; "
	if action == checkComplete {
		joiner = ", "
	}
	result.Output += fmt.Sprintf(
		"\n\nNote: this project's GitHub check run could not be %s (%v). "+
			"The operation itself is unaffected%s%s",
		action, err, joiner, consequence,
	)
	return result
}

func rejectedResult(t Target, reason string) github.ProjectResult {
	metrics.OperationDispatched(t.Project.Tool, t.Operation, "rejected")
	return github.ProjectResult{
		ProjectName: t.Project.Name,
		Tool:        t.Project.Tool,
		Operation:   t.Operation,
		Success:     false,
		Output:      reason,
	}
}

// checkRunName is a Project_Check's name. Operation first, so every diff —
// or every sync — lists together in the checks tab. The name is the check
// run's identity (branch protection matches on it), which is why the
// operator is pointed at the aggregate `turnip` check instead: this one
// only exists on pull requests that touch its Project.
func checkRunName(projectName, operation string) string {
	return fmt.Sprintf("turnip/%s/%s", operation, projectName)
}
