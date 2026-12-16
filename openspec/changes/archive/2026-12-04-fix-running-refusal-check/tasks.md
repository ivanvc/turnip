# Tasks

**The checkpoint that matters is task 3.1**, the reported bug itself: a
plan commented while another plan for the same Project runs on the same
commit. Every other test of this change checks that a check is absent;
only this one checks that the running plan's check is still the one
GitHub shows for that name on that commit, and that the plan's result
completes it. The pilot confirms what GitHub displays (repository owner
steps).

The change is one branch of `refusalCheck` and the tests and docs that
quote its title. Within a wave, tasks touch disjoint files.

## 1. No check for an "already running" refusal (`internal/orchestrator`)

- [x] 1.1 `refusalCheck` creates no check for `refusalRunning`, as the
  design's Decisions 1 and 2 state, and `operationRunningTitle` is
  removed from `titles.go`; `refusalCheck`'s comment says which
  refusals get a check, and the comment in `reject` naming the order
  of the check and the outcome still holds. The tests that quote the
  queued title assert instead that the refused plan creates no check
  run, with the comment row and the `turnip` record unchanged:
  `TestConcurrentOperations_PushDuringAnApply`
  (`concurrent_operations_test.go`) and
  `TestPinnedFlow_PushDuringPlanThenApplyRunsAtThePlan`
  (`pinned_flow_test.go`, whose comment "The refusal records its
  Outcome after it creates the check" goes).
  `TestConcurrentOperations_PlanCommentedWhileTheAutomaticPlanRuns` is
  left to task 3.1. Verify: `go build ./...`, `go vet
  ./internal/orchestrator/`, and `go test ./internal/orchestrator/ -run
  'TestConcurrentOperations_PushDuringAnApply|TestPinnedFlow_PushDuringPlanThenApplyRunsAtThePlan'`
  - _Delta: project-checks (Refusal checks: Plan refused while an
    apply runs)_

## 2. Documentation

- [x] 2.1 `docs/using/pull-requests.md`: the refusal checks table loses
  its row for a plan refused because an operation is running, and "A
  queued check is not a failure" loses its clause on `apply running,
  re-plan once it finishes`; `docs/using/troubleshooting.md` ("An
  operation is already running"): a plan refused this way creates no
  check of its own, since on the same commit one would hide the running
  operation's, and the `turnip` check shows the project as `not
  planned, apply running`. Verify: `make docs-check`, `go test
  ./test/style/`, and no document quotes `re-plan once it finishes`
  outside `openspec/changes/archive/`
  - _Delta: project-checks (Refusal checks)_

## 3. Checkpoint: the same commit

- [x] 3.1 `TestConcurrentOperations_PlanCommentedWhileTheAutomaticPlanRuns`
  asserts the new scenario "A plan commented while another runs on the
  same commit": the only check run named `turnip/diff/web` on that
  commit is the running plan's, still in progress and never updated by
  the refusal; then, given the running plan's result through
  `HandleResult`, that same check is completed and no other check of
  that name exists on the commit. Verify: the test passes at `go test
  -race -count=20`
  - _Delta: project-checks (Refusal checks: A plan commented while
    another runs on the same commit)_

## 4. Final checkpoint and archive

- [x] 4.1 `go build ./...`, `gofmt -l ./internal ./cmd ./test` clean,
  `go vet ./...`, `make test` with `TURNIP_TEST_REDIS_ADDR` set, and
  `make lint`
- [x] 4.2 Every scenario of the `project-checks` delta maps to a test or
  a doc change; `make spec-diff CHANGE=fix-running-refusal-check` shows
  only the delta's intended edits
- [x] 4.3 An intermittent failure is recorded here with its full output,
  not rerun away
- [x] 4.4 Archive the change (`openspec archive
  fix-running-refusal-check`), remove its row from the roadmap's open
  changes, and check that `make openspec-check` passes

## Repository owner steps

Not in the graph:

- Review and commit the change, then deploy the Server.
- In the pilot, comment a plan for a Project while one runs for it on
  the same commit: the checks list keeps showing the running plan's
  check, the comment's row reads the refusal reason, and the running
  check completes with the plan.

## Task Dependency Graph

```json
{
  "waves": [
    { "id": 0, "name": "The refusal and the docs", "model": "Sonnet", "effort": "medium", "tasks": ["1.1", "2.1"] },
    { "id": 1, "name": "Same-commit checkpoint", "model": "Sonnet", "effort": "low", "tasks": ["3.1"] },
    { "id": 2, "name": "Final checkpoint and archive", "model": "Opus", "effort": "medium", "tasks": ["4.1", "4.2", "4.3", "4.4"] }
  ]
}
```

## Deviations recorded at implementation

- 2026-12-04: Task 1.1. The running refusal first fell through to the
  default of `refusalCheck`'s switch; the review made it an explicit
  case with its reason, so the decision is read where the other kinds
  are (design, Decision 2). `TestPinnedFlow_PushDuringPlanThenApplyRunsAtThePlan`
  waits for B's `turnip` record instead of B's check, since no check
  appears there now.
- 2026-12-04: Task 2.1. Its check that no document quotes `re-plan once
  it finishes` was too broad: the main `project-checks` spec quotes it
  until this change is archived, and this change's own artifacts quote
  it as the text being removed. The check ran over `docs/` and
  `README.md`, which quote it nowhere.
- 2026-12-04: Task 3.1. The fake GitHub client gives every check run
  one id, so "the same check is completed" is asserted by its name,
  with exactly one check of that name created on the commit.
- 2026-12-04: Task 4.3. No intermittent failure was seen, including
  task 3.1's test at `-race -count=20` and `make test` with
  `TURNIP_TEST_REDIS_ADDR` set.
