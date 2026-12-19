package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/turnip-sh/turnip/internal/github"
	"github.com/turnip-sh/turnip/internal/lock"
	"github.com/turnip-sh/turnip/internal/metrics"
	"github.com/turnip-sh/turnip/internal/plugin"
	"github.com/turnip-sh/turnip/internal/rpc"
)

var _ rpc.OperationHandler = (*Orchestrator)(nil)

// HandleLog records that operationID has produced output (Requirement
// 7.7/8.2), and observes Runner Job Start Latency the one time this call
// is the one that actually performs the started transition (Decision 2
// in metrics' design.md).
//
// The line argument is deliberately unread. The stream itself is
// load-bearing — the first line arriving is what marks the Operation
// started, which drives the latency metric above and keeps the sweep from
// timing it out — while its payload has no consumer yet. That consumer is
// Slice 26, a real-time output view; the Runner streams every line now so
// the Server has something to accumulate when it exists.
//
// Until then the lines stop in rpc's stream loop: it calls this for the
// first log line of each stream and drops the rest, so a verbose tool
// costs one Redis call per stream rather than one per line. Slice 26 adds
// its own per-line path there.
//
// A dead-code sweep will flag this parameter and rpc.LogLine's three
// fields together. Deleting them forecloses that feature, which is why
// this note is here rather than the obvious tidy-up.
func (o *Orchestrator) HandleLog(ctx context.Context, operationID string, line rpc.LogLine) error {
	justStarted, createdAt, err := o.records.MarkStarted(ctx, operationID)
	if err != nil {
		return err
	}
	if justStarted {
		metrics.ObserveJobStartLatency(time.Since(createdAt))
	}
	return nil
}

// HandleResult finalizes an Operation: Lock (Requirement 7),
// check-run (Requirement 9.2/9.3), and comment (Requirement 10) actions.
// The comment is reached through the Operation's trigger: the Project's
// result is added to it, and when that finishes the trigger's command this
// call dispatches the next command or posts the results comment before it
// returns (finishOperation).
func (o *Orchestrator) HandleResult(ctx context.Context, operationID string, result rpc.OperationResult) error {
	rec, claimed, err := o.records.ClaimForResult(ctx, operationID)
	if err != nil {
		return err
	}
	if !claimed {
		// Already finalized (by a sweep timeout claim) or already deleted
		// — a retried final-result delivery is a no-op (Requirement 7.9).
		return nil
	}

	pr := github.ProjectResult{
		ProjectName: rec.Project.Name,
		Tool:        rec.Project.Tool,
		Operation:   rec.Operation,
		Success:     result.Success,
		Output:      result.Output,
		Changes: github.ChangeCounts{
			Add:     int(result.Changes.Add),
			Change:  int(result.Changes.Change),
			Destroy: int(result.Changes.Destroy),
		},
	}
	// The comment prints per-Project commands, and operation names are
	// per-tool ("diff"/"apply" for Helmfile, "preview"/"up" for Pulumi).
	// internal/github has no Plugin registry to ask, so they are resolved
	// here and carried. An unregistered tool leaves them empty, which
	// omits those commands rather than guessing at a name.
	if p, ok := o.plugins[rec.Project.Tool]; ok {
		pr.PlanOperation = p.GetPlanOperation()
		pr.ApplyOperation = p.GetApplyOperation()
		// Requirement 5: any successful operation's counts can be
		// unreported, the plan included (a quiet Helmfile diff prints no
		// removals; fix-helmfile-diff-removals). A failure's counts are
		// always reported. An unregistered Plugin (pr built above with no
		// Plugin found) leaves counts as reported, per the design.
		if result.Success && !p.ChangesReported(rec.Operation, result.Output) {
			pr.Changes.Unreported = true
		}
	}
	if !result.Success && result.ErrorMessage != "" {
		pr.Output = result.Output + "\n\n" + result.ErrorMessage
	}
	// A mutating Operation's trailer names the commit its plan ran at and
	// the head when the command was given, so a reader can tell when the
	// apply ran something older than the head. Only a reported result
	// carries them; a plan runs at the head and says nothing.
	if p, ok := o.plugins[rec.Project.Tool]; ok && rec.Operation != p.GetPlanOperation() {
		pr.PlanCommit = rec.Commit
		pr.HeadCommit = rec.HeadSHA
	}

	client := o.installationClient(rec.InstallationID)

	if rec.CheckRunID != 0 {
		opts := github.CheckRunOptions{
			Name:   checkRunName(rec.Project.Name, rec.Operation),
			Status: "completed",
			// The name is the check run's stable identity (required
			// status checks and branch protection match on it), so the
			// outcome goes in the title and summary — which is what the
			// checks tab renders under the name.
			Title:   resultTitle(rec, result, pr.Changes),
			Summary: checkRunResultSummary(result.Success, pr.Changes),
		}
		if result.Success {
			opts.Conclusion = "success"
		} else {
			opts.Conclusion = "failure"
		}
		if err := client.UpdateCheckRun(ctx, rec.Owner, rec.Repo, rec.CheckRunID, opts); err != nil {
			slog.ErrorContext(ctx, "updating check run", "operation_id", operationID, "error", err)
			// Surfaced in the comment, not just logged: this result is
			// what reaches the PR, and a check run stuck at "in progress"
			// with no explanation is worse than a noted failure
			// (Requirement 9.5).
			pr = appendCheckRunNote(pr, checkComplete, err)
		}
	}

	// Locked records whether this pull request still holds the Project's
	// Lock once this result has been handled, so the comment can say so
	// and offer the command that releases it. LockNote records why it
	// moved, when it moved.
	//
	// Both are set from the transition the Lock manager confirms, never
	// alongside the decision to attempt one. Announcing before Redis
	// agrees would tell an author a Project is free while it is still
	// held — and the next pull request's plan would then be rejected,
	// naming a pull request whose own comment claims it released.
	//
	// The governing requirement is 7 (Redis/Valkey-Based Locking). An
	// earlier comment here cited "Requirement 6.6-6.8", which describes no
	// Lock lifecycle at all: Requirement 6 is Plan with Destroy Flag and
	// has five criteria. The wrong citation is what made this behavior
	// look specified when nothing specified it.
	// The scope this Operation ran with, for the summary line. Taken from
	// the record the Job was built from, which is what actually reached
	// the tool, rather than re-derived from the trigger line.
	pr.ScopeArgs = rec.ExtraArgs

	pr.Locked = true

	summary := plugin.ChangeSummary{
		Add:     int(result.Changes.Add),
		Change:  int(result.Changes.Change),
		Destroy: int(result.Changes.Destroy),
	}
	ev, planRec := o.lockEventFor(rec, result.Success, summary, pr.Changes.Unreported, result.PlanData)
	if planRec != nil {
		planRec.ImageDigest = o.planImageDigest(ctx, rec)
	}
	tr, lockErr := o.locks.Apply(ctx, rec.ProjectKey, rec.PRNumber, operationID, ev, planRec)
	if lockErr == nil {
		slog.InfoContext(ctx, "operation result received",
			"operation_id", operationID,
			"lock_key", rec.ProjectKey,
			"pr_number", rec.PRNumber,
			"operation", rec.Operation,
			"success", result.Success,
			"lock_event", string(ev),
			"lock_from", string(tr.From),
			"lock_to", string(tr.To),
			"lock_released", tr.Released,
		)
	}
	switch {
	case errors.Is(lockErr, lock.ErrNotRunningOperation):
		// The Lock names another Operation (this one's record expired and
		// another was admitted), so nothing changed. The result is still
		// reported.
		slog.WarnContext(ctx, "lock event from an operation that is not running", "operation_id", operationID, "event", string(ev), "error", lockErr)
	case errors.Is(lockErr, lock.ErrLockedByOtherPR):
		// Another pull request took the Lock while this Operation ran
		// (it was unlocked mid-flight, then planned elsewhere). This pull
		// request holds nothing, so the comment offers neither the apply
		// nor the unlock, both of which the Lock would refuse.
		slog.ErrorContext(ctx, "applying lock event", "operation_id", operationID, "event", string(ev), "error", lockErr)
		pr.Locked = false
	case lockErr != nil:
		slog.ErrorContext(ctx, "applying lock event", "operation_id", operationID, "event", string(ev), "error", lockErr)
	case tr.Released:
		pr.Locked = false
		pr.LockReleased = true
		pr.LockNote = lockNoteFor(ev, tr, rec.Operation)
	case tr.From == "":
		// No Lock existed. The pull request was closed while this
		// Operation was in flight — a race, not a failure, and the result
		// still has to reach the reader.
		pr.Locked = false
	default:
		pr.LockNote = lockNoteFor(ev, tr, rec.Operation)
	}

	pr = o.recordFinishedOutcome(ctx, client, rec, ev, pr)

	if err := o.records.Delete(ctx, operationID); err != nil {
		slog.ErrorContext(ctx, "deleting operation record", "operation_id", operationID, "error", err)
	}
	o.finishOperation(ctx, rec, pr)

	return nil
}

// finishOperation is the last step of finalizing an Operation, after its
// record is deleted: it observes how long the Operation took, logs how it
// ended, and completes the Project in its trigger. The replica that
// completes the last Project of a command begins the next command or posts
// the results comment here, inside the call that finalized the Operation
// (a Runner's RPC or a sweep tick), because shutdown lets those end and
// waits for nothing else.
//
// The trigger is carried on a context that the caller's cancellation does
// not reach. The Operation is already claimed, so no other replica will
// complete this Project: a Runner that hangs up right after sending its
// result must not leave the trigger without it.
func (o *Orchestrator) finishOperation(ctx context.Context, rec *OperationRecord, result github.ProjectResult) {
	if rec.CheckRunError != "" {
		result = appendCheckRunNote(result, checkCreate, errors.New(rec.CheckRunError))
	}
	outcome := "failure"
	if result.Success {
		outcome = "success"
	}
	duration := time.Since(rec.CreatedAt)
	metrics.ObserveOperationDuration(rec.Project.Tool, rec.Operation, duration)
	metrics.OperationDispatched(rec.Project.Tool, rec.Operation, outcome)
	slog.InfoContext(ctx, "operation finished",
		"owner", rec.Owner,
		"repo", rec.Repo,
		"pr_number", rec.PRNumber,
		"project", rec.Project.Name,
		"operation", rec.Operation,
		"operation_id", rec.OperationID,
		"outcome", outcome,
		"duration", duration.Round(time.Millisecond).String(),
	)
	if err := o.completeProject(context.WithoutCancel(ctx), rec.TriggerID, rec.CommandIndex, rec.Project.Name, result); err != nil {
		slog.ErrorContext(ctx, "adding the result to its trigger",
			"operation_id", rec.OperationID, "trigger", rec.TriggerID, "command", rec.CommandIndex, "error", err)
	}
}

// resultTitle and checkRunResultSummary render an Operation's
// outcome for the checks tab. GitHub shows a check run's title (and the
// first part of its summary) directly beneath the name, and the name
// itself must stay stable (it is what required status checks match on),
// so these two fields are where the outcome belongs.
//
// changes is the ProjectResult's own counts, not result.Changes read
// again: it is what HandleResult already worked out, Unreported included
// (Requirement 5.3), so the Title, the Summary and the comment never
// disagree about a Mutating_Operation whose counts do not mean anything.
func resultTitle(rec *OperationRecord, result rpc.OperationResult, changes github.ChangeCounts) string {
	if result.Success {
		return completedTitle(changes, rec.ExtraArgs)
	}
	return failedTitle(rec.Project.Tool, result.FailureCategory, result.ExitCode, result.ErrorMessage)
}

func checkRunResultSummary(success bool, changes github.ChangeCounts) string {
	text := changeSummaryText(changes)
	switch {
	case success && changes.Unreported:
		// Requirement 5.3: no counts, and never "No changes.".
		return "Succeeded."
	case success && text != "":
		return text
	case success:
		return "No changes."
	case text != "":
		return "The operation failed. " + text
	default:
		return "The operation failed."
	}
}

// changeSummaryText spells out an Operation's counts, or "" when there
// are none to show: all zero, or unreported (Requirement 5.3), whose
// counts must not render whatever their values.
func changeSummaryText(c github.ChangeCounts) string {
	if c.Unreported || !c.Any() {
		return ""
	}
	return fmt.Sprintf("add: %d, change: %d, destroy: %d", c.Add, c.Change, c.Destroy)
}

// planImageDigest reads the digest of the image a plan's Pod ran, for
// every Mutating_Operation that follows to run exactly it. It is read at
// the result rather than earlier because the PlanRecord is written here
// and the Pod is still there: Jobs are kept for their TTL.
//
// "" when it cannot be read (the Pod gone, the API failing, or an imageID
// that is not a repository digest). The plan still succeeds, and the
// Mutating_Operation refuses instead of re-resolving the tag.
func (o *Orchestrator) planImageDigest(ctx context.Context, rec *OperationRecord) string {
	log := slog.With("operation_id", rec.OperationID, "job", rec.JobName, "lock_key", rec.ProjectKey)
	if rec.JobName == "" {
		log.ErrorContext(ctx, "recording plan image digest: no job name was recorded for this operation")
		return ""
	}
	status, err := o.jobs.Status(ctx, rec.JobName)
	if err != nil {
		log.ErrorContext(ctx, "recording plan image digest: reading job status", "error", err)
		return ""
	}
	if status == nil || !status.JobFound || status.ImageID == "" {
		log.ErrorContext(ctx, "recording plan image digest: the pod reports no image id")
		return ""
	}
	digest := imageDigest(status.ImageID)
	if digest == "" {
		log.ErrorContext(ctx, "recording plan image digest: the image id is not a pullable sha256 repository digest", "image_id", status.ImageID)
		return ""
	}
	return digest
}
