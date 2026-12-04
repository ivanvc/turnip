# Proposal

## Why

A plan refused because another Operation is running for its Project
gets a `queued` check titled `<operation> running, re-plan once it
finishes`, modeled on the lock wait's queued check. That model does not
fit.

A lock wait's queued check is the only check of its name on that
commit. A plan commented while another plan for the same Project runs is
refused on the same commit, so the refusal's check is a second
`turnip/diff/<project>` beside the one still in progress. GitHub shows
the most recent check run of a name, so the queued check hides the
running one: the pull request shows "Queued" for a plan that is
running, and keeps showing it after that plan completes, since turnip
never completes a queued check. "Queued" also promises something that
never happens: the refused plan is not queued and never runs.

## What Changes

- An Operation refused because another Operation is running for its
  Project creates no check run, whatever triggered it (a comment or a
  push). The refusal reason in the Project's row of the results comment
  is how the author learns of it, as for the other refusals that create
  no check
- Unchanged, and not a new check: the pull request's one aggregate
  `turnip` check keeps listing the refused plan's Project as
  `<project>: not planned, <operation> running`, as it does today. That
  line keeps the `turnip` check in progress, not failed, so a push
  during a running Operation still cannot be merged before the Project
  is planned on the new head
- The end-user docs stop describing the queued check for this refusal

## What you'll see

A collaborator comments `/turnip diff web` while a plan for `web` runs
on the same commit:

| | `turnip/diff/web` in the checks list | `web`'s row in the results comment |
|---|---|---|
| Today | Queued, titled `diff running, re-plan once it finishes`: it hides the running plan's check, and stays Queued after that plan finishes | `` `diff` is already running for this project; try again once it finishes `` |
| After | the running plan's check, in progress until the plan finishes, then its result | unchanged |

A push lands while an apply for `web` runs:

| | Checks list on the new head commit |
|---|---|
| Today | `turnip/diff/web` Queued, titled `apply running, re-plan once it finishes`; `turnip` in progress, listing `web: not planned, apply running` |
| After | no `turnip/diff/web` check; `turnip` in progress, listing `web: not planned, apply running`, as today, so the pull request cannot merge before `web` is planned on the new head |

In both, the results comment's row for `web` gives the refusal reason,
as it does today.

## Not in this change

- The lock wait's queued check (`locked by PR #N, re-plan once it's
  released`): it is the only check of its name on its commit, so it
  hides nothing; it stays as it is

## Capabilities

### New Capabilities

### Modified Capabilities
- `project-checks`: a plan refused because another Operation is running
  creates no check

## Impact

`internal/orchestrator` (the "already running" refusal creates no
check), `docs/using/pull-requests.md` and `docs/using/troubleshooting.md`.

## Dependencies

- **Builds on the archived `fix-concurrent-operations`** (2026-12-04),
  which added the queued check to "Refusal checks" in `project-checks`;
  this change's delta is written on that text, now the main spec's.
