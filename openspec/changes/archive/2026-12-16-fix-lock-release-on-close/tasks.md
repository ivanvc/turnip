# Tasks

**The checkpoint that matters is task 3.1.** It runs the reported bug
end to end, through the real lock manager's listing and release: a
Lock held on a Project the configuration no longer names is released
at close. Tasks 1.1 and 1.2 script the listing with fakes, so only
3.1 shows that the scan finds such a Lock. It also shows that the scan
stops at the repository's prefix. A close that released another
repository's Lock would be a worse bug than the one this change fixes.

Close stops reading the configuration and lists the pull request's
Locks the way bare unlock does, through a helper the two share. The
rest is tests and docs. Within a wave, tasks touch disjoint files.

## 1. Close finds its Locks among the repository's (`internal/orchestrator`)

- [x] 1.1 Add one unexported helper that lists the repository's Locks
  and returns those a pull request holds, sorted by Project name, with
  each name taken from its Lock's key (design, Decision 1). Bare
  `/turnip unlock` (`handleUnlock`, `comment.go`) uses it in place of
  its own listing. `handlePRClosed` (`pullrequest.go`) changes as
  follows:
  - It no longer fetches `turnip.yaml`. It releases each Lock the
    helper returns through `ReleaseOnClose`.
  - The comment lists the released Projects and, as today, each
    pending release as `<project> (released once its running
    <operation> finishes)`.
  - When the listing fails, it releases nothing and posts exactly
    `turnip could not read this pull request's locks, so none were
    released. Reopen and close the pull request to try again.`
  - It deletes the plan-comment record in every case.
  - A release error after the listing follows Decision 3:
    `ErrLockedByOtherPR` is skipped without logging an error; any other
    error is logged with the Lock's key, and that Project is left out
    of the comment.
  - The code comment saying no other source of Project identity exists
    goes.

  These close tests decide what the pull request holds through
  `isLockedByPRFunc` and a `turnip.yaml`; they script the listing
  instead, with `listHeld` (`unlock_test.go`), and keep their
  assertions:
  - `TestHandlePRClosed_ReleasesOnlyLocksHeldByThisPR`
  - `TestHandlePRClosed_NoLocksHeldPostsNoComment`
  - `TestHandlePRClosed_AlwaysDeletesPlanCommentRecord`
    (all three in `pullrequest_test.go`)
  - `TestHandlePullRequest_ClosedForeignPullRequestStillReleasesLocks`
  - `TestHandlePullRequest_ClosedDraftStillReleasesLocks`
  - `TestHandlePullRequest_ClosedEventStillReleasesLocksWhenNotOpen`
    (`closedpr_test.go`)

  Verify: `go build ./...`, `go vet ./internal/orchestrator/`, and `go
  test ./internal/orchestrator/ -run 'Unlock|Close'` passes, including
  the unchanged unlock tests and `close_running_test.go`.
  - _Delta: locking (What releases a Lock: Merge releases every Lock
    the configuration names, A close during an apply);
    pull-request-lifecycle (Closing cleans up: A pull request with
    Locks is closed, A pull request with no Locks is closed, Closed
    while an Operation runs)_
- [x] 1.2 Add `close_config_test.go`, mirroring
  `unlock_config_test.go`, with one test per new scenario. The listing
  is scripted with `listHeld`, and each test asserts the released
  keys, the comment's exact text, and that the plan-comment record is
  deleted:
  - head commit's `turnip.yaml` unparsable (`invalidTurnipYAML`): `web`
    is released and listed;
  - `web` removed from `turnip.yaml`: released and listed;
  - `web`'s directory moved to `frontend`: listed as `web`;
  - listing fails: no `ReleaseOnClose` call, and the comment is the
    could-not-read text;
  - pull request client serving no `turnip.yaml` at all: every Lock
    still released and listed;
  - Locks on `web` and `api`: the comment lists `api` before `web`.

  Verify: `go test -race ./internal/orchestrator/ -run
  'TestClose_.*Config|TestClose_.*Unreadable|TestClose_.*Order'`, or the
  names the file gives them, all pass.
  - _Delta: locking (What releases a Lock: Close with an invalid
    configuration, A Project removed by the pull request, A Project
    renamed by moving its directory, The Locks cannot be read at
    close); pull-request-lifecycle (Closing cleans up: Close with an
    unreadable configuration)_

## 2. Documentation

- [x] 2.1 Update `docs/using/pull-requests.md` and
  `docs/using/troubleshooting.md` as the design's Documentation section
  says:
  - **`pull-requests.md`, "What releases a lock":** merging or closing
    releases every lock the pull request holds, whatever its
    `turnip.yaml` says. Quote the could-not-read comment and its retry.
  - **`pull-requests.md`, "Closed and merged pull requests":** a lock a
    closed pull request still holds is released by reopening and
    closing it, not by `/turnip unlock`.
  - **`troubleshooting.md`, "Lock contention":** `/turnip unlock`
    releases only the commenting pull request's own locks. So a
    reader blocked by another pull request's lock asks for an unlock on
    that pull request while it's open, or reopens and closes it once
    it's closed, waiting for any checks the reopen starts before
    closing.

  Verify:
  - `make docs-check` and `go test ./test/style/` pass;
  - the could-not-read comment is quoted exactly as the `locking`
    delta words it;
  - no page under `docs/` tells a reader to unlock another pull
    request's lock from their own, or to unlock on a closed pull
    request.
  - _Delta: locking (What releases a Lock); pull-request-lifecycle
    (Closing cleans up)_

## 3. Checkpoint: the Lock the configuration no longer names

- [x] 3.1 Add `close_repository_test.go`, using the real lock manager
  (`concurrentOrchestrator`), and seed three Locks:
  - pull request 42 holds a Lock on `web`, which the head commit's
    `turnip.yaml` does not name;
  - another pull request holds `helm-a` in the same repository;
  - pull request 42 also holds `web` in `owner/repo-two`.

  Close 42 in `owner/repo` and assert:
  - only the first Lock is released, and `GetLockStatus` shows the
    other two still held by their holders;
  - the comment is exactly `Unlocked the following projects since this
    PR closed:` followed by `- web`.

  Verify: the test passes at `go test -race -count=20`.
  - _Delta: locking (What releases a Lock: A Project removed by the
    pull request, and "A Lock another pull request holds SHALL be left
    alone")_

## 4. Final checkpoint and archive

- [x] 4.1 `go build ./...` passes, `gofmt -l ./internal ./cmd ./test`
  is clean, and `go vet ./...` passes. `make test` passes with
  `TURNIP_TEST_REDIS_ADDR` set, and `make lint` passes.
- [x] 4.2 Every scenario of both deltas maps to a test or a doc change.
  `make spec-diff CHANGE=fix-lock-release-on-close` shows only the
  deltas' intended edits. The `pull-request-lifecycle` scenario "Unlock
  on a closed pull request" ("closing already released the pull
  request's Locks") still holds.
- [x] 4.3 An intermittent failure is recorded here with its full
  output, not rerun away.
- [x] 4.4 Archive the change (`openspec archive
  fix-lock-release-on-close`), then update the roadmap:
  - remove the change's row from the open changes;
  - drop it from `lock-overview`'s "Depends on" (that column lists
    only open work);
  - add the pilot check under "Next", as `AGENTS.md` asks.

  Check that `make openspec-check` passes.

## Repository owner steps

Not in the graph:

- Review and commit the change, then deploy the Server.
- After deploying, reopen and close each closed pull request still
  holding a Lock (design, Migration Plan). A plan refused with `locked
  by PR #N`, where #N is closed, names one.
- In the pilot, merge a pull request that holds a Project's Lock and
  moves that Project's directory. The close comment lists the Project
  under its old name, and another pull request can plan it. Then remove
  the note from the roadmap's "Next".

## Task Dependency Graph

```json
{
  "waves": [
    { "id": 0, "name": "Close and docs", "model": "Sonnet", "effort": "medium", "tasks": ["1.1", "2.1"] },
    { "id": 1, "name": "Scenario tests and the real lock manager", "model": "Sonnet", "effort": "medium", "tasks": ["1.2", "3.1"] },
    { "id": 2, "name": "Final checkpoint and archive", "model": "Opus", "effort": "medium", "tasks": ["4.1", "4.2", "4.3", "4.4"] }
  ]
}
```

## Deviations recorded at implementation

- 2026-12-16: Task 1.1. The shared helper is `listHeldLocks` in
  `comment.go`, with a `heldByPR` type that replaces `handleUnlock`'s
  local `heldLock`; named unlock uses the type too. The review renamed a
  stale `held is` comment to `found is`, dropped a redundant `held =
  nil` after the could-not-read comment, and gave `handlePRClosed` a doc
  comment saying how it finds its Locks. No other test relied on close
  reading `turnip.yaml`.
- 2026-12-16: Task 1.2. The tests are
  `TestClose_InvalidConfigReleasesAndLists`,
  `TestClose_ProjectRemovedFromConfigStillReleased`,
  `TestClose_MovedDirectoryInConfigListedUnderLockName`,
  `TestClose_UnreadableLocksReleasesNothing`,
  `TestClose_NoConfigurationServedStillReleasesEveryLock` and
  `TestClose_ListsProjectsInNameOrder`. Each also asserts that close
  makes no `GetFile` call.
- 2026-12-16: Task 2.1. The new paragraph in "What releases a lock"
  first split the paragraph on closing during an operation from its
  last sentence; the review moved it after that paragraph. Two lines
  saying a held lock waits "until someone unlocks it"
  (`pull-requests.md`, the bullet on a held lock blocking other pull
  requests; `troubleshooting.md`, the queued `locked by PR #5` check)
  were left as they are: they don't say where to comment, so they are
  not wrong.
- 2026-12-16: Task 3.1. The test is
  `TestClose_ReleasesAnUnnamedProjectAndLeavesOthersAlone`; it passed
  at `-race -count=20`.
- 2026-12-16: Task 4.3. No intermittent failure was seen, including the
  close and unlock tests at `-race -count=20` and `make test` with
  `TURNIP_TEST_REDIS_ADDR` set, where the real-Redis tests ran rather
  than skipped.
