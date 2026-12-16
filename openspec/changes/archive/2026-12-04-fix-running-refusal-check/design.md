# Design

## Context

See `proposal.md` for why; the specs state the behavior. This document
covers where it lives.

Today, dispatching an Operation (`internal/orchestrator/execute.go`)
admits it first (`AcquireForPlan` for a plan, `admitMutating` for a
mutating command), and only then creates its check run and Runner Job.
A refusal goes through one closure, `reject`, which:

1. asks `refusalCheck` what the refusal does to the Project's check,
2. for a plan, records the Project's outcome for the `turnip` check
   (`recordOutcome`), and
3. returns the row the results comment shows.

`refusalCheck` decides per refusal kind. With no check yet, a lock wait
gets a `queued` check (`lockWaitTitle`), an "already running" refusal a
`queued` check too (`operationRunningTitle`), a configuration or
infrastructure refusal a completed `failure`, and anything else none. A
refused mutating command never gets one. With a check already created,
it is completed as `failure`.

```mermaid
flowchart TD
    A[plan admitted?] -->|refused: running| R[reject]
    A -->|refused: lock wait| R
    A -->|admitted| C[create check run] --> J[Record, Job]
    R --> K{refusalCheck}
    K -->|lock wait| Q[queued check]
    K -->|running, today| Q2[queued check: the bug]
    K -->|running, after| N[no check]
    R --> O[recordOutcome: not planned, operation running]
    R --> M[comment row: the reason]
```

## Goals / Non-Goals

**Goals:** an Operation refused because another one is running for its
Project creates no check run, whatever triggered it.

**Non-Goals:** the lock wait's queued check, the comment row and the
`turnip` check's `not planned, <operation> running` line, which all
stay as they are.

## Decisions

### 1. No check, on either commit

The "already running" refusal creates no check, on the running
Operation's commit (a comment) and on a newer one (a push) alike, as
the spec states.

**Alternative considered:** complete the refusal's check as `failure`
rather than queue it.
**Rejected because:** GitHub shows the most recent check run of a name,
so on the running Operation's commit a failed check hides the running
one just as the queued check does, and turns the pull request red for a
plan that is running fine.

**Alternative considered:** keep the queued check on a newer commit (the
push case), where no check of the same name exists to hide.
**Rejected because:** it still promises a run that never comes, and
turnip never completes a queued check, so it stays Queued until the
next plan. The `turnip` check already keeps the pull request from
merging and names the reason, and telling the two cases apart would
need the running Operation's commit at refusal time, a read the
refusal does not make today.

### 2. The decision stays in `refusalCheck`

`refusalRunning` joins the kinds that create no check, and
`operationRunningTitle` goes. `refusalCheck`'s branch for a check that
already exists is unchanged and unreachable for this kind: both
admissions refuse before `CreateCheckRun` is called, so a running
refusal always arrives with no check.

**Alternative considered:** return from `reject` before calling
`refusalCheck` for a running refusal.
**Rejected because:** `refusalCheck` is the one place that says which
refusal gets which check; a second place splits that table, and would
skip the existing-check branch's guarantee (never leave a check in
progress) if admission ever moved after check creation.

### 3. The outcome is still recorded

The refused plan still records `not planned, <operation> running` for
the `turnip` check, before any of its own work: the merge stays blocked
until the Project is planned on the new head. Nothing changes in
`refusalEntry` or `verdict.go`.

## Rendering

| Surface | Today | After |
|---|---|---|
| `turnip/<operation>/<project>` check | a new `queued` check, `<operation> running, re-plan once it finishes` | none; on the same commit the running Operation's check stays the one shown |
| results comment row | `` `<operation>` is already running for this project; try again once it finishes `` | unchanged |
| `turnip` check | `<project>: not planned, <operation> running` | unchanged |

The docs follow: `docs/using/pull-requests.md` drops the queued check's
row from its table of refusal checks and the sentence that cites it;
`docs/using/troubleshooting.md` says the refusal shows in the comment
and the `turnip` check, not as a queued check.

## Verification

- `TestConcurrentOperations_PlanCommentedWhileTheAutomaticPlanRuns`,
  `TestConcurrentOperations_PushDuringAnApply` and
  `TestPinnedFlow_PushDuringPlanThenApplyRunsAtThePlan` assert the
  queued title today; they assert instead that no check run is created
  for the refused plan, and that the comment row and the `turnip` line
  are unchanged.
- The new scenario, a plan commented while another runs on the same
  commit, gets a test: the last check run named `turnip/diff/web` on
  that commit is the running plan's, and the plan's result completes
  it.
- `go test -race ./internal/orchestrator/...` with
  `TURNIP_TEST_REDIS_ADDR` set, then the pilot: comment a plan while one
  runs, and the checks list keeps showing the running one.

## Risks / Trade-offs

- **A refused plan's outcome can overwrite the running plan's on the
  same commit.** `WriteOutcome` writes unconditionally, so if the
  running plan's result is recorded between the refusal's admission and
  its `recordOutcome`, the refusal's `not planned, diff running` lands
  last and keeps the `turnip` check in progress until the next plan.
  Today the gap includes the queued check's GitHub call; with no check
  to create it narrows to a Redis round trip. Closing it needs the
  merge-check spec to say a refusal on the running Operation's own
  commit records nothing; that is a fix of its own, not this change.
- **Queued checks created before the fix stay Queued** on their
  commits; the Project's next plan creates a newer check of the same
  name, which GitHub shows instead.

## Migration Plan

None: no stored state changes shape, and a deploy takes effect for the
next refusal.
