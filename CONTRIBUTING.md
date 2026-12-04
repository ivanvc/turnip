# Contributing to turnip

> **For contributors**: people, or agents working with them, changing
> turnip itself. Writing `turnip.yaml` or running a Server? See
> [the documentation entry page](docs/README.md).

## Setup

The Go, `buf` and `kubectl` versions are pinned in
[`.tool-versions`](.tool-versions); install them with
[asdf](https://asdf-vm.com/) or match them by hand. The other
development tools download themselves on first use.

```sh
make build      # builds bin/server and bin/runner
make test       # docs-check, then go test -race ./...
make lint       # golangci-lint, at the version CI uses
make fmt        # gofmt -w .
```

[`AGENTS.md`](AGENTS.md) lists the common commands, including `make
docs-check`, `make manifests-check`, `make workflows-check` and `make
proto-gen`; building and publishing the images is in
[`docs/development/images.md`](docs/development/images.md).

## How a change moves

turnip is developed spec-first with OpenSpec, under `openspec/`. A change
is a directory, `openspec/changes/<name>/`, and its artifacts are written
one at a time, each reviewed before the next:

1. `proposal.md`: what changes, why, and what is out of scope.
2. Spec deltas under `specs/`: the requirements that change.
3. `design.md`: the decisions, and the alternatives rejected.
4. `tasks.md`: the checkbox plan, with verification checkpoints.

`openspec instructions <artifact> --change <name>` prints each
artifact's template with the project's context and rules from
[`openspec/config.yaml`](openspec/config.yaml); follow those rather than
an archived change, which may predate them.

To review spec deltas, run `make spec-diff CHANGE=<name>`: it shows what
each requirement gains and loses, word by word, rather than the whole
requirement a delta repeats. CI puts the same view on every run's
summary page.

Then the tasks are implemented, and the pull request that finishes them
archives the change, which applies its deltas to `openspec/specs/`; CI
fails a pull request that leaves a finished change unarchived. A reported
bug becomes a `fix-*` change.
[`openspec/roadmap.md`](openspec/roadmap.md) orders the open work; check
it before starting, and add a new change to it.

## Pull requests and review

Open a pull request against `main`. CI must pass: the checks
[`AGENTS.md`](AGENTS.md) lists under its commands, and both images built
for every architecture they are published for. A code owner (see
[`.github/CODEOWNERS`](.github/CODEOWNERS)) reviews every pull request.

## The rules

The rules for code, specs and documentation (writing style, what the
repository must never name, where documentation goes) are in
[`AGENTS.md`](AGENTS.md). They apply to people and agents alike, and are
not repeated here.
