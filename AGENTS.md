# AGENTS.md

This file guides anyone, agent or person, working in this repository.

## What this is

turnip is a GitHub-integrated platform that automates infrastructure-as-code
operations (Terraform, Pulumi, Helmfile) across a repository's projects. A
Server receives GitHub webhooks, determines which `turnip.yaml` projects are
affected by a PR's changed files, and dispatches operations to ephemeral
Kubernetes Runner pods over gRPC. Locking, GitHub App auth, and multi-project
PR comments/check-runs round out the flow. Current behavior is specified
per capability under `openspec/specs/`; the original platform design and
requirements are archived in
`openspec/changes/archive/2026-10-09-multi-iac-automation-platform/`.

The codebase is still early: most of `internal/` is placeholder packages
(`doc.go` only) awaiting their implementation slice; see "Spec-driven
development" below before assuming a package is unimplemented just because
it looks small.

## Commands

```sh
make build      # builds bin/server and bin/runner
make test       # docs-check, then go test -race ./...
make docs-check # lychee: every relative link and #anchor in tracked Markdown resolves
make lint       # golangci-lint run ./... (pinned binary, downloaded to bin/)
make manifests-check # kubeconform over the rendered kind overlay (needs kubectl)
make workflows-check # actionlint over .github/workflows
make openspec-check  # open changes: archived when done, on the roadmap, ordered when overlapping, validated, archived on a scratch copy (needs npx, jq)
make spec-diff [CHANGE=<name>] # what each open change does to the specs, word by word
make fmt        # gofmt -w .
make proto-gen  # cd proto && buf generate
make clean      # rm -rf bin/
```

Single package / single test:

```sh
go test ./internal/config/...
go test ./internal/config/... -run TestParse_ValidRoundTrip -v
go test ./internal/config/... -coverprofile=/tmp/cover.out && go tool cover -func=/tmp/cover.out
```

Go toolchain, `buf` and `kubectl` versions are pinned in `.tool-versions`
(asdf). CI installs the same `buf` and `kubectl`
(`.github/workflows/checks.yml` names both versions, and `release.yml`
kubectl's too); change them together.
The other development tools need no installing:

- **golangci-lint** and **lychee** run from their release binaries, which
  the Makefile downloads into `bin/` on first use and verifies against
  the release's checksums. Each one's version is the image tag in
  `build/tools/<tool>/Dockerfile`, a file never built, kept so
  Dependabot opens a pull request for each release.
- **kubeconform** runs with `go tool -modfile=tools/go.mod`: `tools/` is
  a module of its own, so development tools never touch turnip's
  `go.mod` and `go.sum`, and Dependabot tracks it separately.

Run the linter as `make lint`, never a `golangci-lint` on `PATH`: an
asdf-installed v1 cannot parse this repository's `.golangci.yml`
(`version: "2"`), and any other version may disagree with CI's.

CI (on every push/PR to `main`) runs four jobs side by side
(`.github/workflows/checks.yml`): **test** (`go test -race ./...`,
against a Redis service), **build** (`go build ./...` and a
proto-freshness check, `buf generate` + `git diff --exit-code`),
**lint** (golangci-lint, `make workflows-check`, `make
manifests-check`) and **specs** (`make docs-check`, `make
openspec-check`, and the spec diff, written to the run's summary).
Regenerate proto output if you touch `proto/`, and leave committing it to
a person (see below). A push to `main` also publishes the Server and
Runner images to `ghcr.io/turnip-sh/turnip/server` and `/runner`, after
these checks pass.

## Git is a person's

An agent never commits, stages (`git add`), pushes, merges, rebases, tags
or rewrites history in this repository, whoever runs it, and does not
offer to. A person does those, after reviewing what the agent generated.
Every generated file is reviewed by hand before it lands, and a commit
from an agent removes that review gate.

Read-only inspection is fine and encouraged: `git log`, `git status`,
`git grep`, `git rev-list`, `git check-ignore`. Editing files in the
working tree, `.gitignore` included, is a file edit and is allowed;
acting on the index or on refs is not.

Where the natural next step is a git action (a history rewrite, a
force-push, a new branch), describe precisely what is needed and hand it
over rather than preparing to execute it.

## This repository is public

Nothing identifying the private repository turnip is piloted against may appear
in committed files, commit messages, code comments, image tags or branch names:
repository names, environment names, org names, state paths, cloud account ids,
release names. Use neutral placeholders in examples (`web`, `api`, `project`).
Private planning notes belong in the gitignored `docs/internal/`.

Never add such a name to `.gitignore` to exclude a local scratch file or
symlink: that publishes the name it was meant to hide. Use a generic pattern
instead, or ask for the path to be renamed.

## Writing style for rendered text and docs

Applies to everything turnip renders (check-run titles and summaries, PR
comments, refusal and error messages) and to every Markdown file
(`README.md`, `SECURITY.md`, `docs/`, and `openspec/` specs, changes and
roadmap). `.kiro/` and `openspec/changes/archive/` are history in Kiro's
format and are exempt.

These rules live here, and only here. Task lists and agent prompts don't
restate them; anyone writing such text is expected to have read this
section.

- No em dashes (U+2014). Use a period, comma, colon, semicolon or
  parentheses. En dashes in numeric ranges (`1–5`) are fine. Text
  quoted verbatim from another product's UI (a GitHub status text, say)
  keeps its punctuation, since changing it would misquote what the
  reader will see.
- No middle dot (U+00B7) as a separator. Join parts with commas.
- US English spelling everywhere, specs and code comments included.
- Text turnip renders writes common nouns in lowercase mid-sentence:
  "lock", "project", "operation", "plan" ("This project is free",
  "No projects matched"), never capitalized as in German. The specs'
  prose capitalizes Lock, Project and Operation as defined terms; that
  convention stays in the specs and does not leak into rendered text.

Existing Go comments predate the em dash rule and were left as they are;
new comments shouldn't add em dashes. `test/style/capitalization_test.go`
fails the build on a rendered string literal that capitalizes lock,
project, operation or plan mid-sentence.

## Where documentation goes

Documentation is grouped by audience, so a later slice adds its pages to
the right place instead of growing whichever page it happens to find:

| Audience | Directory | What goes there |
|---|---|---|
| End user (writes `turnip.yaml`, comments on pull requests) | `docs/using/` | the `turnip.yaml` Reference (`turnip-yaml.md`), commands, pull requests, troubleshooting; `docs/getting-started/end-users.md` for a first plan and apply |
| Operator (deploys and configures the Server) | `docs/operating/` | the Server settings Reference (`server-settings.md`), deployment, the GitHub App, Runner access, troubleshooting; `docs/getting-started/operators.md` for a first running Server |
| Developer (works on turnip itself) | `docs/development/` | how turnip is built, and how to add a tool |
| Plugin (per IaC tool) | `docs/plugins/<tool>.md` | a "Using" section (end users) and a "Running" section (operators) |

A page opens by naming its reader. A page links to another audience's
material rather than repeating it. A slice that adds a `turnip.yaml`
field or a Server setting adds its row to the matching Reference
(`docs/using/turnip-yaml.md` or `docs/operating/server-settings.md`);
tests check both References against the code and fail the build on a
missing or stale row. `make docs-check` (lychee, offline, run by `make
test` and CI) checks every relative link and `#anchor` in the
documentation resolves.

## Architecture

### Server / Runner split

- **Server** (`cmd/server`): stateless HTTP service. Receives GitHub
  webhooks, parses `turnip.yaml`, matches modified files against project
  `whenModified` globs, acquires Redis/Valkey locks, creates Kubernetes Jobs
  for Runner pods, and posts consolidated PR comments/check runs. Multiple
  Server instances can run concurrently with no coordination: all state
  lives in Redis, not in-process (see global design's "High Availability
  Design").
- **Runner** (`cmd/runner`): ephemeral, one Kubernetes Job pod per
  operation. Clones the repo at the PR's commit, loads the right Plugin for
  the project's tool, executes the operation, and streams results back to
  the Server over gRPC. Torn down after the operation completes.
- Server and Runner talk over gRPC (`proto/turnip/v1/operation.proto` →
  generated into `internal/grpc/`); the plan is a single streaming RPC
  (`ExecuteOperation`) carrying log lines and a final result.

### The Plugin interface (`internal/plugin`)

One unified Go interface (`Name`, `GetOperations`, `GetPlanOperation`,
`GetApplyOperation`, `Execute`) implemented per IaC tool (Terraform, Pulumi,
Helmfile). Deliberately *not* split into separate Executor/Adapter/Workflow
abstractions: each tool exposes its own native operation names (Terraform:
`plan`/`apply`; Pulumi: `preview`/`up`; Helmfile: `diff`/`apply`/`sync`)
rather than being forced into a standardized vocabulary. `Execute` shells
out to the tool's CLI as a subprocess; there is no in-process business
logic to speak of beyond building args and parsing output. See
`openspec/changes/archive/2026-09-19-plugin-helmfile/design.md` for the concrete Helmfile design,
including the command-execution seam used to make plugin behavior testable
without a real binary or cluster.

### Locking (`internal/lock`)

Redis/Valkey `SET NX` locks (no TTL) are acquired when a plan starts and
held for the PR's lifetime, storing the plan result. Apply re-uses exactly
what was planned from the lock rather than re-planning, preventing
plan/apply drift. Locks release on PR merge/close or via a manual
`/turnip unlock` comment, not on any timer.

### Config (`internal/config`)

Pure library, no I/O beyond accepting `turnip.yaml` bytes: parses, validates
(accumulating *all* violations per call, not just the first), and matches
projects against a modified-file list via glob (`doublestar`, with `**`
support). Has no dependency on GitHub, Redis, gRPC, or the plugin system;
it's a leaf package other slices build on. A `Project`'s `name` defaults to
its `directory` when omitted (directory is required, so it's always a safe
fallback); duplicate names (including defaulted ones) are still rejected.

### GitHub integration (`internal/github`)

GitHub App auth (private key → installation tokens), webhook signature
verification/routing, PR comment trigger parsing (`/{tool|turnip} <op>
[project] [-- extra args]`), check-run lifecycle, and collaborator
authorization for triggered operations.

## Spec-driven development

This repo follows the OpenSpec workflow under `openspec/` (the CLI is
`npx -y @fission-ai/openspec@1.14.0`; project context and per-artifact
rules are in `openspec/config.yaml`):

- Each artifact's conventions are `openspec/config.yaml`'s context and
  rules, which `openspec instructions <artifact> --change <name>` prints
  with the artifact's template. Archived changes are history, not
  templates: one may predate a rule. The archived slice a planned item
  points to is background once that item's change exists.
- `openspec/specs/<capability>/spec.md` is current behavior, one file per
  capability, as SHALL requirements each with WHEN/THEN scenarios. A known
  defect is stated as current behavior, naming the change that fixes it.
- Work is a **change** under `openspec/changes/<name>/`: `proposal.md`,
  then spec deltas (`specs/<capability>/spec.md`, with ADDED, MODIFIED and
  REMOVED requirements; a MODIFIED requirement replaces the whole
  requirement and keeps its scenarios), then `design.md`, then `tasks.md`,
  one artifact at a time, each reviewed before the next. A proposal says
  what is out of scope and where it is deferred. `design.md` documents
  non-obvious decisions with an "Alternative considered / Rejected
  because" note where a real judgment call was made. `tasks.md` is the
  checkbox-tracked plan, with verification checkpoints, ending in a
  `## Task Dependency Graph` JSON of waves; it is also the audit trail for
  deviations found while implementing. `openspec validate <name> --strict`
  checks a change. A reported bug becomes a `fix-*` change. A change with
  no spec-level behavior (tooling, process) sets `skip_specs: true` in its
  `.openspec.yaml`.
- A proposal that changes anything turnip renders (a check, a comment, a
  reply) has a **"What you'll see"** section: the reader's before and
  after, concretely (the checks list, the comment row), so a review sees
  the effect, not just the rule.
- Review spec deltas with `make spec-diff`, not by reading the MODIFIED
  blocks: it shows each requirement's change word by word against the
  text it replaces (the main spec, or the open change it builds on), and
  CI writes it to every run's summary.
- `openspec archive <name>` applies a change's deltas to `openspec/specs/`
  and moves it to `openspec/changes/archive/<date>-<name>/`. A change is
  archived in the pull request that finishes it, as its last task, so the
  main specs always describe `main`; verifying it in the pilot afterward
  is a roadmap note, not a reason to wait. `make openspec-check` fails on
  a change whose tasks are all checked but which is not archived. The
  archive also holds the pre-OpenSpec slices and the original platform
  spec and roadmap, in Kiro's format.
- `openspec/roadmap.md` orders the open work: open changes, planned slices
  without a change yet, and the backlog. A new change is added to it.
  Of two open changes that touch one requirement, the later one names the
  earlier in its "Depends on" column, and its delta is written on the
  earlier one's text: `make openspec-check` fails otherwise (or on an
  open change missing from the roadmap), and archives the open changes in
  that order on a scratch copy. OpenSpec has no order between changes of
  its own; `tools/openspec.sh` reads it from this column and leaves the
  rest to the OpenSpec CLI.
- `design.md` documents architecture for a human to review *before* code
  exists: not a pseudocode draft of the implementation. Favor Mermaid
  diagrams (sequence/state/flowchart) for control flow and multi-actor
  interaction, tables for data/config shapes, and short prose for
  decisions and their rationale ("Alternative considered / Rejected
  because"). Literal Go is reserved for genuinely load-bearing contracts:
  exported function/method signatures, wire-format struct definitions, a
  short atomic script (e.g. a Redis Lua CAS script), never a function
  body with its if/switch control flow spelled out in pseudocode: that
  just pre-writes the implementation for the reviewer to read twice, once
  as "design" and once for real, which defeats reviewing the design before
  committing to it.
- Property-based tests (via `pgregory.net/rapid`) are tagged with a
  comment naming the change or design doc they validate, e.g. `// Feature:
  repository-secrets, Property 1: <name>` (older tests name
  `multi-iac-automation-platform`, the archived global spec), and run
  ≥100 iterations (`rapid.Check`'s default). `gopter`
  was used originally but was replaced (2026-08) after going stale: no
  release since April 2024.
- Unit test assertions use `github.com/stretchr/testify` (`assert`/
  `require`), adopted repo-wide 2026-08: every test file, including
  `rapid.Check` property-test bodies (`*rapid.T` satisfies testify's
  `TestingT`), uses `assert`/`require` rather than hand-rolled
  `if ... { t.Fatalf(...) }` checks. Use `require` wherever the original
  check was fatal (would make no sense to keep evaluating after it fails,
  e.g. a precondition before indexing a slice) and `assert` wherever it
  was non-fatal (e.g. `t.Errorf` inside a loop checking several
  independent things). `.golangci.yml` enables `testifylint` (added
  2026-08 alongside the migration) to enforce this at lint time, notably
  its `require-error` rule (a bare error assertion should be `require`,
  not `assert`, since nothing meaningful should keep running past it) and
  `go-require` rule (never `require` inside an `httptest` handler
  goroutine: its `FailNow`/`runtime.Goexit` doesn't correctly fail the
  test from a non-test goroutine; use `assert` there instead).
- Before starting a change, check `openspec/roadmap.md` for what it
  depends on, and the capability specs it touches for the shapes already
  committed to (e.g. the `Plugin`/`ExecuteOptions`/`Project` structs);
  designs mirror those shapes field-for-field so later changes don't need
  to change them.
