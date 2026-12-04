# Proposal

## Why

Nothing stops two Operations for one Project from running at once on
the same pull request. The Lock keeps other pull requests out, but a
plan from the pull request that holds it is admitted whatever is
running, and a mutating command is admitted while the Lock is
`plan_ready`, which it stays until a result arrives. The results then
move the Lock in the order they finish, not the order they started:

- Two `/turnip apply` comments both run, racing against one cluster or
  state: the failure the Lock exists to prevent.
- An older plan that finishes first moves the Lock to `plan_ready`
  while a newer one still runs, so an apply is admitted against the
  older plan; the newer plan's result then arrives in `plan_ready` and
  is dropped.
- A plan that fails or finds nothing while the Lock is `planning`
  releases it while another plan still runs. That plan's result is
  dropped, and another pull request can take the Lock meanwhile.
- A plan dispatched during an apply (a push mid-apply) is dropped when
  the apply succeeds, or turns a failed apply's Lock back to
  `plan_ready` with a plan made against a half-applied state.
- `/turnip unlock`, or closing the pull request, releases the Lock
  while an Operation runs, so another pull request can plan and apply
  the Project beside it.

A tool with a state lock of its own makes this worse: `terraform plan`
takes its backend's lock, so the second of two overlapping plans would
fail, and from `planning` that failure releases turnip's Lock.

Separately, a mutating command runs on the pull request's head commit,
whatever commit its plan was made at. When the head has moved since the
plan (a push during a plan, a Project planned by name or with `*`
outside `whenModified`, a draft), it runs code nobody planned with the
older plan's arguments, and its Outcome lands in the head's `turnip`
check record. The check can then count the Project as applied on a
commit whose plan was never reviewed or applied. It also merges the
base branch's tip as of its own dispatch, so commits the base branch
gained since the plan are applied without having been planned.

## What Changes

- One Operation per Project at a time. The Lock records the Operation
  running under it, in the same atomic step that admits it, and only
  that Operation's own result, or the sweep finalizing it, clears it.
  Any other Operation for the Project, plan or mutating, is refused
  while it runs, saying which Operation is running. Nothing is queued
  or re-run: as with a lock wait, the author runs the command again
  once the first finishes
- A plan refused that way, automatic or commented, gets a queued check
  and counts as not planned in the `turnip` check, so a push during a
  running Operation leaves the new head blocked until it is planned
- `/turnip unlock` is refused for a Project while an Operation runs
  for it, saying which, so the Lock is released only once that
  Operation's result is known: an apply that fails keeps the Lock held
  against other pull requests, as today. The wait is bounded, since
  `runner-timeouts` finalizes every running Operation by its deadline
- Closing the pull request, merged or not, while an Operation runs
  releases that Project's Lock when the Operation is finalized rather
  than at the close, so no other pull request's Operation starts beside
  it; their plans wait on the Lock meanwhile, as on any other
- An Operation counts as running only while its Operation Record
  exists, so a record that expires without being finalized cannot hold
  the Lock, or refuse an unlock, forever
- The plan record carries the commit the plan ran at and the base
  branch commit merged into it. A mutating command runs against that
  same tree, whatever the head and the base branch's tip are by then:
  its Runner checks out the commit and merges the same base commit into
  it, the Project's configuration is read from the commit, its check is
  created on it, and its Outcome lands in that commit's `turnip`
  record. An apply of an earlier commit's plan therefore never counts
  for the head, and branch protection keeps the pull request from
  merging until the head is planned and applied. A team that wants the
  base branch's newer commits in its applies can require branches to be
  up to date before merging, which forces a push and so a new plan
- A mutating command's section in the results comment names the commit
  whose plan it ran and, when that is not the head, says its result
  counts toward that commit's `turnip` check only
- The end-user docs' "When a stored plan stops being usable" is
  corrected: a push no longer has to invalidate a plan, since applying
  one runs at its own commit, and no push announces a superseded plan
- The note naming the pull request whose Lock refused a plan reads
  `Locked by #N.`, which GitHub links within the repository, so a Lock
  no longer records its pull request's URL, and the link no longer
  depends on having it. Unrelated to concurrency, but folded in because
  this change modifies the same requirements

## Not in this change

- Queueing a refused Operation to run once the first finishes:
  `operation-scheduling`, if wanted
- Stopping the running Operation when a newer plan is requested:
  decided against (2026-11-10). Refusing keeps one Operation per
  Project without interrupting a tool mid-run
- Announcing which plans a push superseded: with a plan pinned to its
  commit, a push supersedes nothing by itself, and a re-plan's own
  result says what it found

## Capabilities

### New Capabilities

### Modified Capabilities
- `locking`: the Lock records its running Operation and refuses any
  other; the plan record carries its commit and base branch commit; a
  mutating command runs against them; a Lock no longer records its pull
  request's URL
- `checkout`: a mutating command checks out its plan's commit and
  merges its plan's base branch commit
- `commands`: `/turnip unlock` is refused while an Operation runs
- `configuration`: a mutating command reads the Project's
  configuration from its plan's commit
- `project-checks`: the queued check of a plan refused for a running
  Operation; a mutating command's check is created on its plan's
  commit
- `merge-check`: the Outcome of a plan refused for a running Operation
- `pr-comment`: a mutating command's section names the commit it
  applied; the blocked note names the pull request as `#N`
- `runner-job`: the Runner receives the base branch commit to merge
  (`TURNIP_BASE_SHA`) rather than the branch's name
- `runner-security`: a mutating command's clone credential is scoped
  from `.gitmodules` at its plan's commit
- `pull-request-lifecycle`: closing a pull request while an Operation
  runs releases its Lock when the Operation finishes; an unmatched
  Project's plan stays appliable after a push, at its own commit

## Impact

`internal/lock` (the running Operation, the plan's commits; the pull
request's URL dropped), `internal/orchestrator` (admission; the commits
a mutating command's Job, check, configuration and Outcome use; the
results comment), `internal/github` (the blocked note, the commit line,
reading a branch's tip), `internal/jobs` and `internal/runner` (the base
commit), and `docs/using/`.

## Dependencies

- **Folds in `fix-plan-survives-push`** (withdrawn 2026-11-11). Its
  defect, a mutating command running on a new head with an older plan,
  is fixed here by running it at the plan's commit rather than
  invalidating plans on every push; its other half, announcing
  superseded plans, is dropped (see Not in this change).
- **`operation-scheduling` depends on this.** Its queue and dependency
  rules build on how a running Operation holds its Lock.
- **Overlaps `fix-lock-release-on-close`.** Both change what closing a
  pull request releases, and the `locking` capability, so they are best
  done one at a time.
