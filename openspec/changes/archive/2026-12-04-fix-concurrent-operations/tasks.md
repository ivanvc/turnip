# Tasks

**The checkpoint that matters is task 6.1.** The lock's tests run each
method alone on miniredis, and the orchestrator's tests drive one
replica. Only two replicas dispatching for one Project at once, through
the whole path (the record built, the admission script, the check, the
Job), show that exactly one Operation is admitted, with no window
between the Lock's write and its record's for a second one to get in.

The module does not build between waves 0 and 2: task 1.1 changes the
`LockManager` contract and task 3.1 moves the orchestrator onto it, so
the tasks in between test their own packages only. Within a wave, tasks
touch disjoint files, and no two implementation tasks edit
`internal/orchestrator` at once; the two checkpoint tests of wave 5 each
add a test file of their own.

After wave 4, a review on the main model reads the whole change against
its deltas and design, and a fix pass applies what it finds, before the
checkpoints.

## 1. The Lock (`internal/lock`)

- [x] 1.1 The Lock as the design's "The Lock value", "The lock
  package's contract" and Decisions 1 to 7 and 10 state: `running`,
  `release_pending`, `plan_commit` and `plan_base_commit` added and
  `pull_request_url` removed; the design's whole-value compare-and-set
  script for creating, changing and deleting a Lock, writing the
  Operation Record beside it on admission, replacing `SET NX` and the
  state compare; `AcquireForPlan`, `Snapshot`, `AdmitMutating`, `Apply`
  with the Operation's id, `EndOperation`, `Unlock` and
  `ReleaseOnClose`; liveness by the record's existence, through the
  record-key function `NewRedisLockManager` now takes; a pending
  release whose Operation is gone deleted by whichever reader finds it;
  `PlanRecord.Commit` and `BaseCommit`, a record without a commit
  reading as no plan; `GetPlan` and `IsLockedByPR` removed. The
  transition table is unchanged. Verify: miniredis tests for every
  design Verification row under "Admission", "The whole-value
  compare-and-set", "Events" and "Unlock and close"; the transition
  table's tests pass unchanged; `go test ./internal/lock/...`
  - _Deltas: locking (One Lock per Project, Acquiring a Lock for a plan
    is atomic, One Operation per Project at a time, The running
    Operation, The plan record, What releases a Lock)_
- [x] 1.2 A rapid property test in `internal/lock/property_test.go`,
  tagged `// Feature: fix-concurrent-operations, Property 1: one
  Operation per Project`: random interleavings of plan and mutating
  admissions from two pull requests, results, `EndOperation`, unlocks,
  closes and record expiries, for one Project, never leave two live
  admitted Operations, and an event never moves a Lock whose running
  Operation is another. Verify: at least 100 iterations pass under
  `go test -race ./internal/lock/...`
  - _Deltas: locking (One Operation per Project at a time, The running
    Operation)_

## 2. The Runner and the comment, outside the orchestrator

- [x] 2.1 The Runner (`internal/runner`) reads `TURNIP_BASE_SHA` in
  place of `TURNIP_BASE_REF`, required as before; the clone fetches
  that commit by SHA into its base ref and merges it, and a commit that
  cannot be fetched fails with a message beginning `clone failed: `.
  The Job still sets the old variable until task 4.1. Verify:
  `clone_test.go` with the base given as a commit (the fetch refspec,
  the merge, the failure); `config_test.go`: a missing
  `TURNIP_BASE_SHA` is reported and `TURNIP_BASE_REF` is no longer
  read; `go test ./internal/runner/...`
  - _Deltas: checkout (The commit checked out, with the base branch
    merged in), runner-job (Runner environment)_
- [x] 2.2 The results comment (`internal/github/comment.go`, and
  `ProjectResult` in `types.go`): the blocked note reads `Locked by #N.`,
  leaving the now unread `BlockingPullRequest.URL` for task 3.1 to
  remove with its last writer; `ProjectResult` gains the plan's commit
  and the head when the command was given, and a mutating command's
  trailer starts with the `pr-comment` delta's commit line, each commit
  as its first seven characters. Verify: `comment_test.go` for both
  commit lines and their place before the lock note, no line for a
  plan or a refused or timed-out Operation, and `Locked by #5.`;
  `go test ./internal/github/...`
  - _Deltas: pr-comment (Section trailer and next steps)_

## 3. One Operation at a time (`internal/orchestrator`)

- [x] 3.1 Admission, as design Decisions 3, 5 and 6 state: the
  Operation's id and record built before admission and written by
  `AcquireForPlan` or `AdmitMutating`; the check run's id added to the
  record afterward with its TTL kept, and `recordStore.Create` removed;
  a mutating command admitted over a `Snapshot`, retried up to five
  times when the Lock moved, refused in the admission table's order; a
  refusal after admission ends the Operation (`EndOperation`) and
  deletes its record; results and the sweep pass the Operation's id,
  and the sweep's abandonment ends the Operation; the "already running"
  refusal with its reason, for a plan the queued check
  `<operation> running, re-plan once it finishes` and the Outcome
  `not planned, <operation> running` (a `running` field beside
  `blocked_by`), for a mutating command nothing; the blocked note
  built from the holder's number, with `BlockingPullRequest.URL`,
  `LockStatus.PullRequestURL` and the record's `pr_url` removed;
  `cmd/server/main.go` passes the record-key function; the
  `LockManager` fakes updated. Verify: tests, in new files so tasks 3.2
  and 4.1 edit others, for a plan commented while the automatic plan
  runs, a push during an apply (refused, the queued check,
  `not planned, apply running`), a second apply refused, Kubernetes
  refusing a Job and the sweep abandoning an Operation each leaving
  nothing running; the existing orchestrator tests pass; `go build ./...`
  - _Deltas: locking (Acquiring a Lock for a plan is atomic, One
    Operation per Project at a time, The running Operation, Admitting a
    mutating command), project-checks (Refusal checks), merge-check
    (Outcomes)_
- [x] 3.2 Unlock and close (`comment.go`, `pullrequest.go`): unlock
  through `Unlock`, its reply's third list
  `Not unlocked (an operation is running, unlock once it finishes):`
  with `- <project> (<operation>)` lines; close through
  `ReleaseOnClose`, the close comment's
  `- <project> (released once its running <operation> finishes)` lines,
  and no comment when there is nothing to list. Verify: tests for an
  unlock refused while an apply runs and taken when nothing runs or its
  record is gone; a close during an apply (the Lock held, another pull
  request's plan waiting on it, released when the apply is finalized
  whatever its result, the comment's line); a pull request reopened
  while its release is pending still releasing
  - _Deltas: commands (Unlock command), locking (What releases a
    Lock), pull-request-lifecycle (Closing cleans up)_

## 4. Running at the plan's commits

- [x] 4.1 As design Decisions 8 and 9 and "Where each commit comes
  from" state: `GetBranchHead` on the GitHub client (the
  `git/ref/heads/<branch>` endpoint) and on every fake; the base
  branch's tip read once per command that plans, a failure refusing
  those plans before their Locks with
  `reading base branch <branch>: <error>` and the check
  `base branch could not be read`; the Operation Record's `commit` and
  `base_commit` (the head and that tip for a plan, the plan record's
  for a mutating command), and a successful plan's carried into its
  plan record; a mutating command reading the configuration at its
  plan's commit (the head's when the same, otherwise fetched once per
  commit within the command), taking the Project by name, running the
  override and image checks on it, and refused with
  `reading the configuration at <sha>: <error>` when it cannot;
  `jobs.OperationParams` setting `TURNIP_COMMIT_SHA` from `commit` and
  `TURNIP_BASE_SHA` from `base_commit`; the check created on `commit`
  and the Outcome written to its record; a mutating result carrying its
  plan's commit and the head for the trailer. Verify: tests for an
  apply after the head moved (the Job's two variables, the
  configuration read at A giving `--environment staging`, the check
  and the Outcome on A, the trailer naming both commits), an apply
  after the base branch moved (M1 in the Job), both refusals, and
  `client_test.go` for `GetBranchHead`; `go test ./...`
  - _Deltas: checkout (The commit checked out, with the base branch
    merged in), configuration (Configuration file discovery),
    runner-job (Runner environment), locking (The plan record,
    Admitting a mutating command, A new plan supersedes the stored plan
    when it is dispatched), project-checks (Check name and lifecycle,
    Refusal checks), merge-check (A record per pull request and head
    commit), pr-comment (Section trailer and next steps),
    pull-request-lifecycle (A push re-plans and supersedes matched
    plans, Drafts are not planned automatically)_

## 5. Documentation

- [x] 5.1 `docs/using/pull-requests.md`: "When a stored plan stops
  being usable" rewritten (a push no longer invalidates a plan; an
  apply runs at its plan's commits, with its check and its `turnip`
  result there; one operation per project at a time), a close during a
  running operation under "What releases a lock", and the blocked note
  `Locked by #N.`; `docs/using/commands.md`: unlock refused while an
  operation runs, and its reply; `docs/using/troubleshooting.md`: an
  operation refused as already running, `base branch could not be
  read`, `reading the configuration at <sha>`, and a base commit gone
  after a force-push. Verify: `make docs-check`; every quoted string
  matches the deltas
  - _Deltas: commands (Unlock command), locking (One Operation per
    Project at a time, What releases a Lock), pull-request-lifecycle (A
    push re-plans and supersedes matched plans), pr-comment (Section
    trailer and next steps)_

## 6. Checkpoint: two replicas and a pinned apply

- [x] 6.1 Two replicas sharing one miniredis, in the style of
  `two_replicas_test.go`: both dispatch an apply for `web` from the
  same pull request at the same moment, then a plan and an apply; each
  time exactly one Runner Job and one check exist, the other refused as
  already running; two pull requests racing to plan `web` leave one
  holder. Verify: `go test -race -count=20` on the test passes
- [x] 6.2 The pinned flow end to end through a trigger, in the style of
  `trigger_flow_test.go`: a plan at A, a push of B during it (refused
  as already running), the plan finishing (`plan_ready` at A), the base
  branch moving, then `/turnip apply web`: the Job at A with base M1,
  the check on A, A's `turnip` record applied and B's unchanged, and
  the trailer naming A and B. Verify: the test passes

## 7. Final checkpoint

- [x] 7.1 `go build ./...`, `gofmt -l ./internal ./cmd ./test` clean,
  `go vet ./...`, `make test`, `make lint`, and `buf generate` leaves no
  diff
- [x] 7.2 Every scenario in the deltas maps to a test or a doc change;
  `openspec validate fix-concurrent-operations --strict` passes;
  `openspec/roadmap.md` shows the change as implemented
- [x] 7.3 An intermittent failure is recorded here with its full
  output, not rerun away

## Repository owner steps

Not in the graph:

- Review and commit the change.
- Deploy the Server and Runner images together, with no Operation in
  flight (design, Migration Plan), then re-plan any plan held from
  before: Locks written before the change have no plan commit, so their
  applies ask for a new plan.

## Task Dependency Graph

```json
{
  "waves": [
    { "id": 0, "name": "The Lock", "model": "Opus", "effort": "medium", "tasks": ["1.1"] },
    { "id": 1, "name": "Property, Runner, comment and docs", "model": "Sonnet", "effort": "medium", "tasks": ["1.2", "2.1", "2.2", "5.1"] },
    { "id": 2, "name": "Admission", "model": "Opus", "effort": "medium", "tasks": ["3.1"] },
    { "id": 3, "name": "Unlock and close", "model": "Sonnet", "effort": "medium", "tasks": ["3.2"] },
    { "id": 4, "name": "Pinned commits", "model": "Opus", "effort": "medium", "tasks": ["4.1"] },
    { "id": 5, "name": "Integration checkpoints", "model": "Sonnet", "effort": "medium", "tasks": ["6.1", "6.2"] },
    { "id": 6, "name": "Final checkpoint", "model": "Opus", "effort": "medium", "tasks": ["7.1", "7.2", "7.3"] }
  ]
}
```

## Deviations recorded at implementation

- 2026-11-25: Task 2.2. `ProjectResult` has no marker for a timed-out
  result, so the commit line is drawn whenever `PlanCommit` is set and
  the result was not refused by a Lock (`BlockedBy` nil). Task 4.1 sets
  `PlanCommit` and `HeadCommit` only for a mutating command whose Runner
  reported a result.
- 2026-11-25: Task 1.1. The record's TTL comes with its key function in
  `lock.Records{Key, TTL}`, given to `NewRedisLockManager`, rather than
  in `Admission`. `ErrNoPlan` and `ErrNoLock` went with `GetPlan`, their
  only user. `LockStatus` gained the live running Operation, and
  `ErrLockContended` moved to `errors.go`. Every read, read-only calls
  included, passes through one step that deletes a Lock whose release
  is pending once its Operation is no longer live (Decision 7's
  "whichever reader finds it"), so a result whose own record expired
  under a pending release finds no Lock. `AdmitMutating` reports a moved
  Lock as `ErrLockMoved`; an event or `EndOperation` from an Operation
  the Lock does not name returns `ErrNotRunningOperation`. Test helpers
  keep their signatures so `state_test.go` is unchanged.
- 2026-11-25: Task 3.1. The token scope (which may read `.gitmodules`)
  is resolved before admission, since admission writes the whole record,
  so a refused Operation can cost one more GitHub read. A failed record
  update after admission reads `updating operation record: <error>`
  under the same `operation could not be recorded` title. Reading
  ownership and the plan is one snapshot now, so either failing refuses
  as `reading lock: <error>`, the admission table's last row, where the
  ownership read used to read as "no lock" and the plan read as
  `retrieving plan:`. `OperationKey` and `OperationTTL` are exported
  for `cmd/server`; `recordStore.Create` survives as a test-only helper
  for the tests that seed records by hand.
- 2026-11-25: Task 4.1. A command's base branch tip and its
  configurations at older commits live in a per-command scope
  (`commandscope.go`), read lazily and at most once. A mutating
  command's override checks now run after the snapshot's admission
  table, since they check the Project as configured at the plan's
  commit; plans keep their order (overrides, the base branch read,
  admission). A mutating command's `clone:` settings and `.gitmodules`
  token scope are read at the plan's commit too. A pull request with no
  base branch skips the read and leaves `base_commit` empty, though the
  Runner still requires `TURNIP_BASE_SHA`, as it required
  `TURNIP_BASE_REF`. A Project whose tool differs between the plan's
  commit and the head still takes its operation name and provisioning
  from the head's Plugin (the design's risk note).
- 2026-11-25: Review and fix pass (after wave 4, three lenses on the
  main model). Fixed: (1) a compare-and-set whose reply was lost (the
  client retries after a dropped connection, and the retry finds the
  value its first run wrote) read as a lost race, so an admitted
  Operation was refused as running by itself, leaving a Lock naming an
  Operation with no check or Job; the lock now re-reads after a 0 or an
  error and counts holding exactly what it wrote as written (a delete is
  not read back: two callers deleting one Lock would both see it gone,
  which CI's real-Redis `TestApply_ConcurrentReleaseHasOneWinner`
  caught on 2026-12-01), and the orchestrator ends an Operation whose
  admission failed with an error, best effort. (2) The record's updates
  after admission (`SetCheckRun`, `SetJobName`) read and overwrote, so
  they could resurrect a finalized record or drop a concurrent
  `MarkStarted`; they are a compare-and-set now that never recreates a
  record. (3) `TURNIP_BASE_SHA` is optional, empty meaning no base
  branch, so the `checkout` and `runner-job` deltas agree; the
  `runner-job` delta no longer lists it as required. (4) The `locking`
  scenario "A push re-plans a matched Project" said an apply during the
  re-plan is refused as no longer valid; under the admission table it is
  refused as already running, and the scenario says so. (5) A
  `runner-security` delta: the clone credential's scope reads
  `.gitmodules` at the commit the Operation checks out. (6) The
  end-user docs corrected (unlock and close in "What releases a lock",
  another pull request kept out by the lock rather than refused as
  running, the commit line quoted, a commented plan's queued check), and
  `docs/operating/github-app.md` names the base branch read. Not fixed,
  accepted: a GitHub call (the check run) now sits between admission and
  the Job, so a check creation slower than the start timeout lets the
  sweep time the Operation out; an override refusal at apply does not
  say it came from the plan's commit.
- 2026-11-25: Not this change. `make lint` (golangci-lint 2.15.0, pinned
  in `296ddaa`) failed before this change on two discarded receives of
  an error value from `3a3c2eb`: `internal/plugin/command.go` (a
  `//nolint:errcheck` with its reason, since staticcheck rejects the
  `_ =` spelling) and `internal/runner/reporter_test.go` (the value now
  read into the failure message). Fixed so task 7.1's lint passes; they
  can be split off into their own commit.
- 2026-11-25: Task 7.2. The review's scenario map found three delta
  scenarios without a deterministic test; each now has one: an apply
  during a re-plan refused as already running
  (`concurrent_operations_test.go`), other Projects proceeding while one
  runs (`two_replicas_admission_test.go`), and a push leaving an
  unmatched Project's plan appliable at its own commit
  (`pinned_flow_test.go`). Task 7.3: no intermittent failure was seen,
  including task 6.1's tests at `-count=20` and `-count=100`.
