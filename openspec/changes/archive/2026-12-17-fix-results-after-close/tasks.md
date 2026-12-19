# Tasks

**The checkpoint that matters is task 5.1**, the pilot's sequence end
to end: a diff runs, the pull request closes, and the diff's result
arrives. It is the reported bug exactly, and the only test that crosses
every piece this change touches with nothing scripted between them:
- the close handler leaving a pending release;
- the lock manager releasing on the result and saying it was the close's
  (Decision 3);
- the result path choosing the close's note;
- `postResults` reading a closed pull request and an empty listing
  (Decisions 1 and 2);
- the renderer dropping every command.

The other tests check each piece with the rest scripted.

Within a wave, tasks touch disjoint files.

## 1. The lock manager reports the close's release (`internal/lock`)

- [x] 1.1 Implement design Decisions 3 and 4 in `internal/lock`:
  - **`Transition`** gains `ByClose bool`. `Apply` and `EndOperation`
    set it when they release because a close was waiting
    (`ReleasePending`); every other transition leaves it false.
  - **`LockStatus`** gains `ReleasePending bool` and `PlanArgs
    []string`, which `statusOf` copies from `LockData`.
    `ReleasePending` is true only while the Operation is live, since a
    read that finds a pending release with no live Operation already
    deletes the Lock.

  Tests in a new `internal/lock/release_by_close_test.go`:
  - after `ReleaseOnClose` on a running Operation, `Apply` returns
    `Released` and `ByClose`, both for a successful plan and for a
    failed apply;
  - `EndOperation` does the same;
  - with no close waiting, `ByClose` is false, including for a release
    the event causes by itself (a failed plan from `planning`);
  - `GetLockStatus` and `ListLocks` report `ReleasePending` while the
    Operation runs, and a stored plan's `PlanArgs`.

  Verify: `go build ./...`, `go vet ./internal/lock/`, and `go test
  -race ./internal/lock/` passes.
  - _Delta: locking (Results report what happened to the Lock: the
    close's release); pr-comment (Footer: the Locks a close is waiting
    on, the replay sentence)_

## 2. The comment speaks for the whole pull request (`internal/github`)

- [x] 2.1 Implement the rendering half of design Decision 2:
  - **Types (`types.go`):** `PullRequestLocks` and `HeldLock`, with the
    fields in the design's tables, and `ProjectResult.LockReleased`.
  - **The builder:** `BuildConsolidatedComment(results, pr,
    maxPartsPerProject, notices...)`, the signature the design shows.
  - **The footer,** as the delta's "Footer" requirement reads:
    - the open-pull-request table, and the closed sentences;
    - when `Known` is false, the fallback built from the comment's own
      results (`Locked`, `LockReleased`, `ScopeArgs`);
    - `lock` for one Project and `locks` for several, with names in
      alphabetical order.
  - **Sections:** none offers a command when `Closed` is set, even with
    `Locked`.
  - **Every caller passes the new argument:**
    - the two in `internal/orchestrator/comments.go` pass
      `github.PullRequestLocks{}` until 3.1 wires the real value. With
      `Known` false, that keeps today's footer apart from `lock` for one
      Project;
    - the test callers in `internal/github`, and in
      `internal/orchestrator/apply_offer_test.go` and
      `mutation_changes_test.go`.
  - **The existing footer assertion** in `comment_test.go` takes the
    singular wording.

  Tests in a new `internal/github/footer_test.go`: one per row and
  sentence of the "Footer" requirement, and one per new scenario of
  "Section trailer and next steps".

  Verify: `go build ./...`, `go vet ./internal/github/`, and `go test
  -race ./internal/github/ ./internal/orchestrator/` passes.
  - _Delta: pr-comment (Footer; Section trailer and next steps)_

## 3. The orchestrator reads the pull request (`internal/orchestrator`)

- [x] 3.1 The pull request's state and Locks, read in `postResults`
  (design Decisions 1 and 2):
  - **Once per trigger,** before either comment is rendered:
    - `GetPullRequest` sets `Closed` (`!Open`);
    - `listHeldLocks` sets `Held`. Each `HeldLock` gets `Scoped` from
      its `PlanArgs`, and `ReleasedAfter` from its running Operation's
      name when `ReleasePending` is set.
  - **Fallbacks:** a failed state read renders as open (`Closed` false),
    and a failed listing sets `Known` false. Each failure is logged, and
    the comment is still posted.
  - **One value for both comments:** the trigger's plan comment and
    apply comment render from it.

  Test fakes: every fake client whose test posts a results comment
  answers `GetPullRequest` with an open pull request by default. Many
  embed a nil `github.GitHubClient`, so an unanswered call panics; run
  the whole package to find them. `fakeExecuteClient`, which
  `sitesClient` and the pinned-flow clients build on, can also be set to
  report the pull request closed or the read failing, and it counts the
  reads.

  Tests in `comments_test.go`:
  - the reads happen once per trigger, even when it posts both a plan
    comment and an apply comment;
  - each fallback.

  Verify: `go vet ./internal/orchestrator/` and `go test -race ./...`
  pass.
  - _Delta: pr-comment (Footer: read when the comment is posted, the
    two fallbacks)_
- [x] 3.2 The close's note and `LockReleased` (design Decisions 3 and
  5):
  - **`lockNoteFor`** returns ``Lock released: the pull request was
    closed while this <operation> ran. This project is free for another
    pull request to plan against.`` whenever the transition's `ByClose`
    is set, naming the Operation, ahead of the event's own row. Its
    generic `Lock released.` fallback goes.
  - **`HandleResult` (`result.go`) and the start-timeout sweep
    (`sweep.go`)** set the result's `LockReleased` when the confirmed
    transition released the Lock.
  - **Unchanged:** abandonment and refusals after admission.

  Tests in a new `close_note_test.go`:
  - the close's note after a successful plan, a failed apply, and a
    start timeout, each with `LockReleased` set;
  - a release with no close waiting keeps its event's note.

  Update `lockstate_test.go` for `lockNoteFor`'s new parameter.

  Verify: `go vet ./internal/orchestrator/` and `go test -race
  ./internal/orchestrator/` pass.
  - _Delta: locking (Results report what happened to the Lock)_

## 4. Scenario tests

- [x] 4.1 Add `results_after_close_test.go` with one test per scenario
  not covered elsewhere, on the real lock manager
  (`concurrentOrchestrator`). Name its tests `TestAfterClose_...` and
  prefix its helpers with `afterClose`, since 5.1 adds a file to the
  same package at the same time.
  - **`pr-comment`, "Footer":**
    - a Lock on a Project the comment does not carry;
    - an apply releasing one of two Locks;
    - the last Lock released;
    - a Lock the close did not release;
    - the Locks cannot be read for the footer;
    - whether the pull request is closed cannot be read.
  - **`pr-comment`, "Section trailer and next steps":** a result after
    the pull request closed, and a closed pull request still holding a
    Lock.
  - **"A Lock the close did not release"** needs no failed close: a
    pull request reported closed whose Lock has no pending release is
    the state such a close leaves.
  - **The unreadable listing** uses a fake lock manager's
    `listLocksFunc`.

  Verify: `go test -race -count=20 ./internal/orchestrator/ -run
  'TestAfterClose_'` passes.
  - _Delta: pr-comment (Footer; Section trailer and next steps)_

## 5. Checkpoint: the pilot's sequence

- [x] 5.1 Add `results_after_close_e2e_test.go` on the real lock manager,
  with tests named `TestAfterCloseE2E_...` and helpers prefixed
  `afterCloseE2E`:
  - **The sequence:**
    1. a diff for `web` is admitted and left running;
    2. the pull request closes through the close handler, and the fake
       client reports it closed from then on. The close comment lists
       `web (released once its running diff finishes)`;
    3. the diff's result arrives with changes.
  - **What the results comment shows:**
    - `web`'s section carries ``Lock released: the pull request was
      closed while this diff ran. This project is free for another pull
      request to plan against.``;
    - it offers no command;
    - it ends with `This pull request is closed and holds no locks.`
    - `web`'s Lock is gone.
  - **A second test, with an apply for `api` also running from another
    trigger:**
    - the diff's comment ends with ``This pull request is closed. Its
      lock on `api` is released once its running apply finishes.``;
    - once the apply's result arrives, its comment ends with `This pull
      request is closed and holds no locks.`

  Verify: `go test -race -count=20 ./internal/orchestrator/ -run
  'TestAfterCloseE2E_'` passes.
  - _Delta: pr-comment (Footer: closed while a plan runs, closed while
    two Operations run); locking (Results report what happened to the
    Lock: closed while a plan runs)_

## 6. Documentation

- [x] 6.1 Update `docs/using/pull-requests.md` as the design's
  "Documentation" section lists:
  - **"Closed and merged pull requests":** results that finish after
    the close are still posted. They offer no command, and the comment
    ends by saying whether the pull request still holds a lock.
  - **The passage on a lock that stays held:** the footer lists every
    lock the pull request holds, from any comment, and the locks this
    comment released.
  - **The passage on the commands a comment offers:** the comment closes
    by naming every project the pull request holds a lock on, and the
    ones it released, and offers no command on a closed pull request.

  Verify: `make docs-check` and `go test ./test/style/` pass.
  - _Delta: pr-comment (Footer; Section trailer and next steps)_

## 7. Final checkpoint and archive

- [x] 7.1 `go build ./...` passes, `gofmt -l ./internal ./cmd ./test`
  is clean, and `go vet ./...` passes. `make test` passes with
  `TURNIP_TEST_REDIS_ADDR` set, and `make lint` passes.
- [x] 7.2 Every scenario of the two deltas maps to a test or a doc
  change, and `make spec-diff CHANGE=fix-results-after-close` shows
  only the deltas' intended edits.
- [x] 7.3 An intermittent failure is recorded here with its full
  output, not rerun away.
- [x] 7.4 Archive the change (`openspec archive
  fix-results-after-close`), then update the roadmap:
  - remove the change's row from the open changes;
  - add its pilot check under "Next".

  Check that `make openspec-check` passes.

## Repository owner steps

Not in the graph:

- Review and commit the change, then deploy the Server.
- In the pilot, merge a pull request while its diff runs. The close
  comment lists the project as released once its running diff finishes.
  The diff's results comment then:
  - carries ``Lock released: the pull request was closed while this
    diff ran. This project is free for another pull request to plan
    against.``;
  - offers no command;
  - ends with `This pull request is closed and holds no locks.`

  Then remove the note from the roadmap's "Next".

## Task Dependency Graph

```json
{
  "waves": [
    { "id": 0, "name": "Lock manager, rendering and docs", "model": "Sonnet", "effort": "medium", "tasks": ["1.1", "2.1", "6.1"] },
    { "id": 1, "name": "The pull request's state and Locks", "model": "Sonnet", "effort": "medium", "tasks": ["3.1"] },
    { "id": 2, "name": "The close's note", "model": "Sonnet", "effort": "medium", "tasks": ["3.2"] },
    { "id": 3, "name": "Scenario tests and the pilot's sequence", "model": "Sonnet", "effort": "medium", "tasks": ["4.1", "5.1"] },
    { "id": 4, "name": "Final checkpoint and archive", "model": "Opus", "effort": "medium", "tasks": ["7.1", "7.2", "7.3", "7.4"] }
  ]
}
```

## Deviations recorded at implementation

- 2026-12-17: Task 2.1. The closed flag reaches `nextSteps` through an
  unexported `ProjectResult.closed` field, which `BuildConsolidatedComment`
  sets on each result, instead of a parameter on `splitDetailSection`
  and `buildDetailSectionPart`, which many tests call directly. The
  review added a doc comment to `aLock`.
- 2026-12-17: Task 3.1. Some tests built an Orchestrator with no lock
  manager, so the new listing panicked:
  `TestProperty_ConsolidatedCommentContainsAllProjectResults`, and
  `testCommentsOrchestrator`'s callers. Both now get a
  `fakeLockManager`.
  - The property test's panic left a rapid failure file under
    `internal/orchestrator/testdata/`, which the review removed after
    the test passed. It was a deterministic failure, fixed in this
    task, not an intermittent one.
  - `gateClient` (`mutationrequirements_gate_test.go`) counts
    `GetPullRequest` reads to assert the gate's own. The results
    comment now adds one, so only reads made before a Runner Job exists
    count as the gate's, and the refusal-first test now expects 2 reads
    instead of 1.
  - Only `fakeExecuteClient`, `fakeCommentClient` and `fakePRClient`
    needed a default `GetPullRequest`. The fakes that already answered
    it return open pull requests.
- 2026-12-17: Task 3.2. `lockstate_test.go` needed no change, since none
  of its tests calls `lockNoteFor`. A direct test of the new parameter
  is in `close_note_test.go`.
- 2026-12-17: Task 4.1. The tests call `postResults` directly with
  hand-built results over real Locks (`acquireIdle`), rather than
  finishing Operations; tasks 3.2 and 5.1 cover the finishing path.
  `afterCloseClient` wraps `sitesClient` to record the posted bodies.
- 2026-12-17: Task 5.1. The tests use `fakeCommentEventClient`, wrapped
  to report the pull request closed, instead of `sitesClient`: only it
  lets the real comment handler read `turnip.yaml`. The Projects are
  `web` and `api` from `twoReplicaYAML`. The second test also asserts
  that the close comment lists `api` as released once its apply
  finishes.
- 2026-12-17: Review. The negative checks were run on copies, restoring
  each file:
  - with commands still offered on a closed pull request, 5 tests
    failed;
  - with `Apply` not reporting `ByClose`, 7 failed;
  - with `postResults` never seeing the pull request closed, 6 failed;
  - with the footer ignoring the listing, 6 failed.

  Both tests of task 5.1 failed in every case but the first, where
  the diff's test did.
- 2026-12-17: Task 7.3. No intermittent failure was seen, including the
  new tests at `-race -count=20` and `make test` with
  `TURNIP_TEST_REDIS_ADDR` set, where the real-Redis tests ran. One run
  during task 3.2 failed on that task's own wrong assertion (a free Lock
  reports `Locked` false, not a nil status), which it fixed.
