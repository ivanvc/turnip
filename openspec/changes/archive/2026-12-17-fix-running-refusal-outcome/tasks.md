# Tasks

**The checkpoint that matters is task 4.1**, the race. A plan is
refused while the Lock still names the running plan, but that plan's
Outcome is already in the record. This is the worst effect of the bug:
the `turnip` check stuck in progress, blocking the merge. It is also why
the design reads the commit from the Lock, not from the Operation Record
(Decision 1). The other tests show the refusal leaves the record alone
when nothing else is happening; only 4.1 shows that the order of the two
writes no longer matters.

The Lock records its running Operation's commit, and the refused plan
skips recording its Outcome when that commit is its own. Within a wave,
tasks touch disjoint files.

## 1. The Lock records the running Operation's commit (`internal/lock`)

- [x] 1.1 `RunningOperation` gains `Commit` (JSON `commit`, omitted when
  empty), exactly as the design's Decision 1 shows. The admission
  compare-and-set writes it with the id and name, and admission results
  and snapshots return it. Tests in `admission_test.go`:
  - a plan refused by a running Operation gets that Operation's commit in
    its admission result (extend
    `TestAdmission_LiveRunningOperationRefusesAPlan`), and so does a
    mutating command
    (`TestAdmission_LiveRunningOperationRefusesAMutatingCommand`);
  - a snapshot returns the commit;
  - a Lock whose stored value has no `commit` decodes with an empty one.

  Verify: `go build ./...`, `go vet ./internal/lock/`, and `go test
  -race ./internal/lock/` passes.
  - _Delta: merge-check (Outcomes: "An Operation runs at the commit its
    Outcome is recorded on")_

## 2. The refused plan records nothing on its own commit (`internal/orchestrator`)

- [x] 2.1 Implement design Decision 2 in three places:
  - **`admission` (`execute.go`):** set the running Operation's commit
    from the same value as the Operation Record's `Commit`.
  - **The running refusal:** carries the running Operation's commit
    beside its name.
  - **`reject`'s plan branch:** skips `recordOutcome` when that commit
    equals the refused plan's (the head), and records as today when it
    is empty. The comment row and the absence of a Project check are
    unchanged.

  Then update the tests:
  - `TestConcurrentOperations_PlanCommentedWhileTheAutomaticPlanRuns`
    (`concurrent_operations_test.go`) also asserts that the refusal
    leaves the Project's record entry and the `turnip` check untouched,
    and that the plan's result then sets the entry.
  - `testAdmission` (`harness_test.go`) keeps naming no commit: it
    stands for a Lock written before this change.

  Verify: `go build ./...`, `go vet ./internal/orchestrator/`, and `go
  test -race ./internal/orchestrator/` passes, including
  `TestConcurrentOperations_PushDuringAnApply` and
  `TestPinnedFlow_PushDuringPlanThenApplyRunsAtThePlan`, which are
  unchanged.
  - _Delta: merge-check (Outcomes: the "already running" row at another
    commit; A plan refused while an Operation runs; A plan commented
    while another runs on the same commit)_
- [x] 2.2 Add `running_refusal_outcome_test.go`, built on the real lock
  manager (`concurrentOrchestrator`), with one test per scenario:
  - **The Project applied on the head commit, so `turnip` passed; a plan
    for it running on that commit; a second commented plan refused:**
    no `turnip` check run is created or updated for the refusal, and the
    entry still reads applied.
  - **The apply of the head's plan running; a commented plan refused:**
    the entry is unchanged, then reads applied once the apply's result
    arrives.
  - **An apply admitted with `testAdmission`, whose Lock names no commit;
    a plan refused:** the refusal records `not planned, apply running`.

  Verify: `go test -race -count=20 ./internal/orchestrator/ -run
  '<the file's tests>'` passes; report the pattern used.
  - _Delta: merge-check (Outcomes: A plan commented while another runs
    on the same commit, A plan commented while an apply of the head's
    plan runs, The running Operation's commit cannot be read)_

## 3. Documentation

- [x] 3.1 Update `docs/using/troubleshooting.md` ("An operation is
  already running") and `docs/using/pull-requests.md` ("Red means the
  author has something to fix") as the design's Documentation section
  says. The `turnip` check lists `not planned, <operation> running`
  only for a refusal on a newer commit. A plan commented on the same
  commit leaves `turnip` as it was, and the running operation's result
  updates it.

  Verify: `make docs-check` and `go test ./test/style/` pass, and
  neither page says that every refusal of this kind shows in the
  `turnip` check.
  - _Delta: merge-check (Outcomes)_

## 4. Checkpoint: the running plan finishes first

- [x] 4.1 Add `running_refusal_race_test.go`, on the real lock manager:
  1. start a plan for the Project through the real flow, so its Lock
     names it running at the head;
  2. write that plan's Outcome to the head's record, as its result would
     just before the refusal is handled;
  3. comment a second plan, which is refused as already running.

  Assert that the entry is still the plan's Outcome, not `not planned,
  diff running`, and that the `turnip` check reflects the plan's
  Outcome.

  Verify: the test passes at `go test -race -count=20`.
  - _Delta: merge-check (Outcomes: The running plan finishes first)_

## 5. Final checkpoint and archive

- [x] 5.1 `go build ./...` passes, `gofmt -l ./internal ./cmd ./test`
  is clean, and `go vet ./...` passes. `make test` passes with
  `TURNIP_TEST_REDIS_ADDR` set, and `make lint` passes.
- [x] 5.2 Every scenario of the `merge-check` delta maps to a test or a
  doc change, and `make spec-diff CHANGE=fix-running-refusal-outcome`
  shows only the delta's intended edits.
- [x] 5.3 An intermittent failure is recorded here with its full
  output, not rerun away.
- [x] 5.4 Archive the change (`openspec archive
  fix-running-refusal-outcome`), then update the roadmap:
  - remove the change's row from the open changes;
  - add its pilot check under "Next".

  Check that `make openspec-check` passes.

## Repository owner steps

Not in the graph:

- Review and commit the change, then deploy the Server.
- In the pilot, after an apply, comment `/turnip diff` twice on the same
  commit. The second comment's row reads `` `diff` is already running
  for this project; try again once it finishes ``, `turnip` stays
  passed, and the first plan's result updates it. Then remove the note
  from the roadmap's "Next".

## Task Dependency Graph

```json
{
  "waves": [
    { "id": 0, "name": "The Lock's commit and the docs", "model": "Sonnet", "effort": "medium", "tasks": ["1.1", "3.1"] },
    { "id": 1, "name": "The refused plan", "model": "Sonnet", "effort": "medium", "tasks": ["2.1"] },
    { "id": 2, "name": "Scenario tests and the race checkpoint", "model": "Sonnet", "effort": "medium", "tasks": ["2.2", "4.1"] },
    { "id": 3, "name": "Final checkpoint and archive", "model": "Opus", "effort": "medium", "tasks": ["5.1", "5.2", "5.3", "5.4"] }
  ]
}
```

## Deviations recorded at implementation

- 2026-12-17: Task 1.1. `redis.go` needed no change: admission results
  and snapshots copy the whole `RunningOperation`. The shared `admitApply`
  test helper now sets a commit, so the mutating-command test can check
  it. The Lock stored without `commit` is tested by decoding a pre-change
  value directly (`TestLockData_StoredRunningWithoutCommitDecodesEmpty`),
  not through Redis.
- 2026-12-17: Task 2.1. `runningRefusal` takes the whole
  `lock.RunningOperation` at all three call sites, and the refusal keeps
  its commit as `runningCommit`. The review rewrote `runningRefusal`'s
  doc comment for the new parameter.
- 2026-12-17: Task 2.2. The tests are
  `TestRunningRefusalOutcome_PlanCommentedWhileAnotherRunsAfterAnApply`,
  `TestRunningRefusalOutcome_PlanCommentedWhileTheHeadsApplyRuns` and
  `TestRunningRefusalOutcome_RunningOperationNamesNoCommit`. The last
  admits its apply through `AdmitMutating` with `testAdmission`, since an
  apply is a mutating admission.
- 2026-12-17: Task 3.1. `docs/using/pull-requests.md` ("One operation per
  project at a time") still said a plan refused this way gets a `queued`
  check, which `fix-running-refusal-check` removed; its docs task had
  missed the sentence. It now says such a plan creates no check of its
  own, with the same-commit qualification.
- 2026-12-17: Task 4.1. The test is
  `TestRunningRefusalRace_PlanOutcomeRecordedBeforeTheRefusal`. Its agent
  could not edit `execute.go`, so the review ran the negative checks on a
  copy, restoring the file each time. With recording never skipped, or
  with admission leaving the commit unset, exactly the four same-commit
  tests failed: this one,
  `TestConcurrentOperations_PlanCommentedWhileTheAutomaticPlanRuns`, and
  the first two of task 2.2. With every running refusal skipped,
  `TestConcurrentOperations_PushDuringAnApply`,
  `TestPinnedFlow_PushDuringPlanThenApplyRunsAtThePlan` and
  `TestRunningRefusalOutcome_RunningOperationNamesNoCommit` failed.
- 2026-12-17: Task 5.3. No intermittent failure was seen, including the
  change's tests at `-race -count=20` and `make test` with
  `TURNIP_TEST_REDIS_ADDR` set, where the real-Redis tests ran.
