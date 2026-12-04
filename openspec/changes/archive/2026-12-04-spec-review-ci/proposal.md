# Proposal

## Why

Reviewing a change's specs has become the weak point of the workflow.
A MODIFIED delta repeats a whole requirement, so a one-clause change
hides in a long paragraph whose earlier text lives in another file; a
change finished but left unarchived until it is deployed makes the next
changes build on its text instead of the main specs; and nothing checks
that two open changes modifying one requirement are archived in the
right order. Two defects reached implementation this way (the "already
running" refusal's queued check, and a lock release counted twice), and
with a second contributor every change becomes a pull request someone
else reviews.

## What Changes

- `make spec-diff [CHANGE=<name>]` prints, for every requirement an open
  change adds, modifies, removes or renames, a word-level diff against
  the text it replaces (the main spec, or the open change it builds on),
  and its scenarios added, removed or changed; CI writes it to the run's
  job summary
- `make openspec-check`, run by CI, fails on a change whose tasks are
  all checked but which is not archived, on an open change missing from
  the roadmap, and on two open changes that touch one requirement unless
  one names the other in the roadmap's "Depends on" column; it validates every open change that has specs, and archives all
  of them in that order on a scratch copy
- A change is archived in the pull request that finishes it, as its
  last task, rather than once it is deployed; the main specs then
  describe `main`
- A proposal that changes anything turnip renders (a comment, a check,
  a reply) shows the reader's before and after in a "What you'll see"
  section
- `AGENTS.md`, `CONTRIBUTING.md` and `openspec/config.yaml` state these
  rules

## Not in this change

- An Action that archives changes on merge: an unreviewed spec rewrite,
  which also cannot settle archive order between overlapping changes
  (decided 2026-12-03)
- A review of specs by a subagent before implementation: a working
  practice, not tooling

## Capabilities

### New Capabilities

### Modified Capabilities

None: development tooling and process only (`skip_specs`).

## Impact

A script, `tools/openspec.sh`, built on the OpenSpec CLI, `jq` and
`git diff --word-diff`, the Makefile,
`.github/workflows/checks.yml`, `AGENTS.md`, `CONTRIBUTING.md` and
`openspec/config.yaml`.

## Dependencies

- None. Adopting it archived `fix-concurrent-operations` (2026-12-04),
  the one change finished but unarchived.
