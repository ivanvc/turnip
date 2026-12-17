# Proposal

## Why

A plan refused because another Operation is running for its Project
records `not planned, <operation> running` as its Project's Outcome on
the refused plan's commit, and the `turnip` check reflects it. On a newer
commit, such as a push while an apply runs, that is right. Nothing else
would keep the new head from merging before the Project is planned
there.

On the running Operation's own commit, it is wrong. That Operation is
the plan (or apply) the refused one duplicates, and it records the
Project's real Outcome when it finishes. Recording the refusal as well
does two things:

- **It reverses what the check shows.** The Project reads `not planned`
  while it is being planned. A `turnip` check that had completed goes
  back to in progress as a new check run. The plan that is actually
  running leaves the check alone, but a second comment changes it.
- **The two writes race.** When the running Operation's result is
  recorded first, the refusal's `not planned` lands last. The `turnip`
  check then stays in progress, blocking the merge, until the Project is
  planned again.

Found in the pilot on 2026-12-17. Commenting `/turnip diff` twice on the
same commit opened a new `turnip` check run on the second comment, and
none on the first. `fix-running-refusal-check` (archived 2026-12-04)
removed this refusal's Project check for the same reason, but kept its
Outcome on every commit. It should have fixed both.

## What Changes

- A plan refused because an Operation is running for its Project records
  no Outcome when that Operation runs at the refused plan's commit. The
  pull request's record and the `turnip` check stay as they are, and the
  running Operation's own result sets the Outcome when it finishes.
- The commit an Operation runs at is the one its result is recorded on:
  - a plan's is the head commit it was started on;
  - a mutating Operation's is its plan's commit.

  So a plan commented while an apply of the head's plan runs records
  nothing either; the apply records `applied` or `apply failed`.
- On any other commit, the refusal records `not planned, <operation>
  running` as today. This covers a push while an Operation runs for the
  Project at an older commit.
- When turnip cannot read the running Operation's commit (a Lock
  written before this change names none), the refusal records `not planned,
  <operation> running`, as today. Recording nothing could let a newer
  commit merge unplanned, while recording on the same commit at worst
  keeps the check in progress until the next plan (decided 2026-12-17).
- The end-user docs say the `turnip` line appears only for a refusal on
  a newer commit.

## What you'll see

`web` was applied on the head commit, so `turnip` has passed, titled
`1/1 projects up to date`. A collaborator comments `/turnip diff web`,
and the plan starts. They comment `/turnip diff web` again while it
runs:

| | `turnip` after the second comment | `turnip` when the plan finishes |
|---|---|---|
| Today | a new check run, in progress, titled `0/1 projects up to date`, listing `` `web`: not planned, diff running `` | updated with the plan's Outcome; or, when the plan's result was recorded just before the refusal's, still in progress and listing `not planned, diff running` until `web` is planned again |
| After | unchanged: passed, `1/1 projects up to date` | updated with the plan's Outcome, as after a single comment |

The second comment's row in the results comment is unchanged:
`` `diff` is already running for this project; try again once it
finishes ``.

A push lands while an apply for `web` runs at the previous commit:

| | `turnip` on the new head |
|---|---|
| Today | no check yet, so GitHub shows a required `turnip` as "Expected" and blocks the merge; the commit's record lists `` `web`: not planned, apply running ``, which the check shows once it is published |
| After | unchanged |

## Not in this change

- **Publishing the `turnip` check when a plan starts:** not planned. The
  check stays at GitHub's "Expected" until an Outcome exists
  (`merge-check`, "When the check is published"). A re-plan on the same
  commit changes nothing the pull request has to apply.
- **Running the second request after the first instead of refusing
  it:** `operation-scheduling` (open).

## Capabilities

### New Capabilities

### Modified Capabilities
- `merge-check`: a plan refused because an Operation is running records
  its Outcome only on a commit other than the one that Operation runs at

## Impact

- **`internal/lock`:** the Lock records its running Operation's commit
  beside its id and name, written by the admission compare-and-set and
  returned with them.
- **`internal/orchestrator`:** admission sets that commit from the
  Operation Record's, and the refused plan skips `recordOutcome` when
  it is its own commit (design, Decision 1, on why not the Operation
  Record).
- **Tests:** `TestConcurrentOperations_PlanCommentedWhileTheAutomaticPlanRuns`
  gains an assertion that the refusal leaves the record unchanged. The
  tests of a refusal on a newer commit keep theirs:
  `TestConcurrentOperations_PushDuringAnApply` and
  `TestPinnedFlow_PushDuringPlanThenApplyRunsAtThePlan`.
- **Docs:** `docs/using/troubleshooting.md` ("An operation is already
  running") and `docs/using/pull-requests.md` (the `turnip` check's
  "Red means the author has something to fix").

## Dependencies

- **Builds on the archived `fix-concurrent-operations`** (2026-12-04),
  which added the "already running" row to `merge-check`'s Outcomes.
  This change's delta is written on that text, now the main spec's.
- **Builds on the archived `fix-running-refusal-check`** (2026-12-04),
  which removed the same refusal's Project check. Its design's Decision
  3 kept the Outcome on every commit; this change narrows that to a
  newer commit.
- **Overlaps `fix-invalid-config-check-on-comment`** (open), which also
  modifies `merge-check`. If both deltas modify the same requirement,
  the later one names the earlier in the roadmap's "Depends on" column.
- Nothing depends on it.
