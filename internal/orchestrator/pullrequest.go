package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/turnip-sh/turnip/internal/config"
	"github.com/turnip-sh/turnip/internal/github"
	"github.com/turnip-sh/turnip/internal/lock"
)

// HandlePullRequest reacts to pull_request webhooks: "opened"/"synchronize"
// trigger the auto-plan flow (Requirement 2), "closed" releases Locks
// (Requirement 11). Every other action is a no-op.
func (o *Orchestrator) HandlePullRequest(ctx context.Context, event *github.WebhookEvent) error {
	client := o.installationClient(event.Installation.ID)

	switch event.Action {
	case "opened", "synchronize", "ready_for_review", "reopened":
		// "reopened" joins this arm rather than getting one of its own,
		// so that everything wanted comes from the arm it joins: the
		// matched-Project set from handlePlanTrigger, the draft guard
		// below, and the fork refusal after it. A separate arm would have
		// to repeat the last two, and two copies of a security check
		// drift apart.
		//
		// A draft is work its author has marked unfinished, so turnip
		// does not act on it of its own accord: no Lock, no Runner Job,
		// no comment. A comment trigger still works — being a draft
		// changes when turnip acts on its own, never what it can be
		// asked to do.
		//
		// The test lives here rather than before the switch on purpose.
		// Guarding the whole handler would skip "closed" too, and a
		// draft's Locks would stop being released — silently, and for
		// exactly the pull requests most likely to be abandoned rather
		// than closed cleanly. Inside the arm, "closed" is unreachable
		// from it by construction.
		//
		// It also returns before handlePlanTrigger, whose first act is
		// fetching turnip.yaml, so a skipped draft costs one webhook and
		// no API call.
		//
		// "ready_for_review" needs no special case: GitHub sends it with
		// the payload's draft field already false, so it falls through
		// this test and plans as though the pull request had just been
		// opened.
		if event.PullRequest.Draft {
			return nil
		}
		// A pull request whose code comes from another repository is
		// refused outright: its head commit and the turnip.yaml read
		// from that commit are both chosen by whoever opened it, and an
		// automatic plan runs with no authorization check by design.
		//
		// Placed in this arm for the same reason the draft test is, and
		// it matters more here: guarding the whole handler would stop
		// "closed" releasing Locks, and a foreign pull request holding
		// one from before this check would strand it with no lifecycle
		// event left to discharge it.
		//
		// Before handlePlanTrigger, whose first act is fetching
		// turnip.yaml — on a foreign pull request that file is
		// attacker-controlled, so reading it is already a step too far.
		if event.PullRequest.IsForeign(event.Repository) {
			slog.WarnContext(ctx, "refusing operation on a pull request from another repository",
				"owner", event.Repository.Owner,
				"repo", event.Repository.Name,
				"pr_number", event.PullRequest.Number,
				"head_owner", event.PullRequest.HeadRepo.Owner,
				"head_repo", event.PullRequest.HeadRepo.Name,
				"actor", event.PullRequest.Author,
			)
			return github.ErrRefused
		}
		return o.handlePlanTrigger(ctx, client, event)
	case "closed":
		return o.handlePRClosed(ctx, client, event)
	default:
		return nil
	}
}

func (o *Orchestrator) handlePlanTrigger(ctx context.Context, client github.GitHubClient, event *github.WebhookEvent) error {
	cfg, err := fetchConfig(ctx, client, event.Repository.Owner, event.Repository.Name, event.PullRequest.HeadSHA, o.catalog)
	if err != nil {
		// A repository with no turnip.yaml anywhere hasn't opted into
		// turnip, and this handler runs on every PR open and every push
		// to one — commenting here would put "turnip.yaml was not found"
		// on every pull request in the repository. Stay silent; the
		// Operation is skipped either way.
		//
		// This is only true of the *automatic* trigger. An explicit
		// Trigger Comment still reports the missing file
		// (HandleIssueComment), because there a human asked turnip to do
		// something and silence would be the confusing answer. A
		// turnip.yaml that exists but is invalid also still comments
		// here: that repository *has* opted in, so its breakage should
		// be visible rather than silently skipped.
		if errors.Is(err, ErrConfigMissing) {
			return nil
		}
		// An invalid configuration is the author's to fix, so a required
		// `turnip` check fails for it, rather than waiting forever with the
		// reason only in the comment (aggregate-check-run Requirement 7.1).
		o.markAutomaticVerdict(ctx, client, prRefFor(event), o.records.MarkConfigInvalid)
		_, postErr := client.PostComment(ctx, event.Repository.Owner, event.Repository.Name, event.PullRequest.Number, configErrorComment(err))
		return postErr
	}

	modifiedFiles, err := client.GetModifiedFiles(ctx, event.Repository.Owner, event.Repository.Name, event.PullRequest.Number)
	if err != nil {
		return fmt.Errorf("orchestrator: getting modified files for %s/%s#%d: %w", event.Repository.Owner, event.Repository.Name, event.PullRequest.Number, err)
	}

	matched := config.MatchProjects(cfg.Projects, modifiedFiles)
	if len(matched) == 0 {
		// Nothing to plan is reported, as `skipped`: without it, requiring
		// `turnip` would block every pull request that touches no Project
		// (aggregate-check-run Requirement 6.3).
		o.markAutomaticVerdict(ctx, client, prRefFor(event), o.records.MarkEmpty)
		return nil
	}

	targets := planTargetsFor(matched, o.plugins, cfg.Clone)

	// The automatic plan is a trigger of one command. The webhook HTTP
	// handler responds as soon as this method returns: startTrigger records
	// the trigger and dispatches in the background, and the results comment
	// is posted by whichever replica finalizes its last Operation.
	return o.startTrigger(ctx, client, triggerMeta{
		Repo:           event.Repository,
		InstallationID: event.Installation.ID,
		PRNumber:       event.PullRequest.Number,
		HeadSHA:        event.PullRequest.HeadSHA,
		BaseRef:        event.PullRequest.BaseRef,
		HeadRef:        event.PullRequest.HeadRef,
		Commands:       [][]Target{targets},
	}, nil)
}

// markAutomaticVerdict records a whole-commit fact the automatic plan found
// — an invalid configuration, or nothing affected — and publishes it.
// There is no comment for a failure here to join, so it is logged; the
// next trigger or push on the pull request publishes again.
func (o *Orchestrator) markAutomaticVerdict(ctx context.Context, client github.GitHubClient, ref prRef, mark func(context.Context, prRef) error) {
	err := mark(ctx, ref)
	if err == nil {
		err = o.publishAggregate(ctx, client, ref)
	}
	if err != nil {
		slog.ErrorContext(ctx, "publishing the aggregate check", "owner", ref.Owner, "repo", ref.Repo, "pr_number", ref.PRNumber, "error", err)
	}
}

func prRefFor(event *github.WebhookEvent) prRef {
	return prRef{
		Owner:    event.Repository.Owner,
		Repo:     event.Repository.Name,
		PRNumber: event.PullRequest.Number,
		HeadSHA:  event.PullRequest.HeadSHA,
	}
}

// handlePRClosed releases every Lock the pull request holds, found among
// the repository's Locks as bare unlock finds them, never by reading
// turnip.yaml, so a Project the pull request renamed or removed is
// released too. A Lock with a running Operation is released when that
// Operation ends. When the Locks cannot be read, none is released and the
// comment says how to retry. The plan-comment record is deleted in any
// case.
func (o *Orchestrator) handlePRClosed(ctx context.Context, client github.GitHubClient, event *github.WebhookEvent) error {
	owner, repoName, prNumber := event.Repository.Owner, event.Repository.Name, event.PullRequest.Number

	var unlocked []string
	held, err := o.listHeldLocks(ctx, owner, repoName, prNumber)
	if err != nil {
		slog.ErrorContext(ctx, "listing locks at PR close", "owner", owner, "repo", repoName, "pr_number", prNumber, "error", err)
		if _, postErr := client.PostComment(ctx, owner, repoName, prNumber,
			"turnip could not read this pull request's locks, so none were released. Reopen and close the pull request to try again."); postErr != nil {
			slog.ErrorContext(ctx, "posting could-not-read comment", "owner", owner, "repo", repoName, "pr_number", prNumber, "error", postErr)
		}
	}
	for _, h := range held {
		key := projectKey(owner, repoName, h.name)
		// Through the transition table, for the same reason as the
		// manual unlock: a closing pull request releases from any
		// state, and the day that stops being true there has to be a
		// row to change rather than a caller to remember.
		tr, running, err := o.locks.ReleaseOnClose(ctx, key, prNumber)
		if err != nil {
			// A Lock that changed hands since the listing is the ordinary
			// case, not a problem worth logging on every close.
			if !errors.Is(err, lock.ErrLockedByOtherPR) {
				slog.ErrorContext(ctx, "releasing lock on PR close", "owner", owner, "repo", repoName, "pr_number", prNumber, "lock_key", key, "error", err)
			}
			continue
		}
		if running != nil {
			// Released once that Operation ends, not now.
			slog.InfoContext(ctx, "lock release on PR close pending: an operation is running", "lock_key", key, "pr_number", prNumber, "operation_id", running.ID, "operation", running.Operation)
			unlocked = append(unlocked, fmt.Sprintf("%s (released once its running %s finishes)", h.name, running.Operation))
			continue
		}
		if tr.Released {
			slog.InfoContext(ctx, "lock released on PR close", "lock_key", key, "pr_number", prNumber)
			unlocked = append(unlocked, h.name)
		}
	}

	if len(unlocked) > 0 {
		body := "Unlocked the following projects since this PR closed:\n"
		for _, name := range unlocked {
			body += fmt.Sprintf("- %s\n", name)
		}
		if _, err := client.PostComment(ctx, owner, repoName, prNumber, body); err != nil {
			slog.ErrorContext(ctx, "posting unlock comment", "owner", owner, "repo", repoName, "pr_number", prNumber, "error", err)
		}
	}

	if err := o.records.DeletePlanCommentRecord(ctx, owner, repoName, prNumber); err != nil {
		slog.ErrorContext(ctx, "deleting plan comment record", "owner", owner, "repo", repoName, "pr_number", prNumber, "error", err)
	}

	return nil
}
