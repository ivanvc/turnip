# Tasks

**The checkpoint that matters is task 2.1:** `make openspec-check` run
on the real tree, which the program's own tests (built on an in-memory
tree) cannot stand in for: it calls the OpenSpec CLI to validate and to
archive every open change on a scratch copy.

## 1. Tooling and process

- [x] 1.1 `tools/openspec.sh`: `check` (validation of every open change
  with specs; a finished change left unarchived, from `openspec list
  --json`; an open change missing from the roadmap; open changes touching
  one requirement, from `openspec show --json --deltas-only`, without one
  naming the other in "Depends on"; then an archive of all of them, in
  that order, on a scratch copy) and `diff` (the changes archived in
  order on a scratch copy, each one's effect on the specs shown by `git
  diff --word-diff`; text or markdown). Verify: each failure reproduced
  on a scratch copy (a finished change, an unlisted change, an unordered
  overlap, a cycle), and `shellcheck tools/openspec.sh`. Deviation: first
  written as a Go program in the `tools/` module with its own parser of
  the spec format; replaced before landing, since the OpenSpec CLI
  already parses the specs (its JSON output), and a diff of what archive
  actually writes cannot disagree with OpenSpec the way a second parser
  could
- [x] 1.2 Makefile targets `openspec-check` and `spec-diff`. Verify: both
  run on the tree
- [x] 1.3 `checks.yml` runs `make openspec-check` and writes the spec diff
  to the run's summary. Verify: `make workflows-check`
- [x] 1.4 `AGENTS.md`, `CONTRIBUTING.md` and `openspec/config.yaml`: the
  spec diff for review, archiving in the finishing pull request, the
  roadmap ordering overlapping changes, a proposal's "What you'll see".
  Verify: `make docs-check`
- [x] 1.5 Adoption: archive `fix-concurrent-operations`, the one finished
  change, and point the roadmap and the proposals built on it at the main
  specs. Verify: every archived requirement equals its delta

## 2. Checkpoint and archive

- [x] 2.1 `make openspec-check` passes on the tree, with
  `fix-lock-release-on-close` and `fix-running-refusal-check` validated
  and archived in order on a scratch copy
- [x] 2.2 Archive this change (`openspec archive spec-review-ci`), as the
  rule it adds asks

## Repository owner steps

Not in the graph: review and commit; the `Spec diff` step's summary
appears on the next CI run.

## Task Dependency Graph

```json
{
  "waves": [
    { "id": 0, "name": "Tooling and process", "model": "Opus", "effort": "medium", "tasks": ["1.1", "1.2", "1.3", "1.4", "1.5"] },
    { "id": 1, "name": "Checkpoint and archive", "model": "Opus", "effort": "medium", "tasks": ["2.1", "2.2"] }
  ]
}
```
