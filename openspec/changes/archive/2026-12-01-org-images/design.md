# Design

## Context

See `proposal.md` for why; the specs state the behavior. This document
covers how the images get built and published, and how the rest of the
move is carried out.

Today:

- `ci.yml` runs one job on pushes to `main` and on pull requests:
  build, docs links, tests, lint, proto freshness, manifests. It builds
  no image.
- `release.yml`, on a `v*` tag, renders `turnip-install.yaml` (a `sed`
  of `newTag: latest` in the release overlay) and runs goreleaser, which
  builds `ghcr.io/ivanvc/turnip-server` and `-runner` for `linux/amd64`
  only, tags them with the version and `latest`, and creates the GitHub
  Release. It has never run.
- Both Dockerfiles build in a `golang` stage that runs on the target
  platform, so an `arm64` build would compile Go under emulation.
- The Makefile's `docker-push` pushes `docker.io/ivan/turnip:server-<tag>`
  and `:runner-<tag>`; `test-kind` builds `ghcr.io/ivanvc/turnip-*:dev`.
- The labels and audiences are constants in `internal/jobs`, read by
  `internal/rpc` and `internal/runnerauth`; the module path is in
  `go.mod`, every import, `tools/go.mod` and the proto's `go_package`.
- The repository is `ivanvc/turnip`; this clone's `origin` still uses
  its former name, `ivanvc/ares`.

## Goals / Non-Goals

Beyond the specs:

- **Goals:** one way to build the images, used by pull requests, `main`,
  releases and the Makefile; workflow mistakes caught on the pull
  request, not after the merge; nothing for the owner to build by hand.
- **Non-goals:** reproducible builds; the website on `turnip.sh`;
  signatures and SBOMs (`signed-images`).

## The workflows

```mermaid
flowchart LR
    PR[pull request] --> C1[checks]
    PR --> B[build images: both architectures, no push]
    M[push to main] --> C2[checks] --> P[publish images: commit SHA]
    T[push v* tag] --> V{version tag?} -- no --> X[fail, publish nothing]
    V -- yes --> C3[checks] --> P2[publish images: version] --> R[render install manifest, create the GitHub Release]
```

| File | Trigger | Jobs | Permissions |
|---|---|---|---|
| `checks.yml` | called only | today's CI job, unchanged | `contents: read` |
| `images.yml` | called only | build both images for both architectures; push when asked | `contents: read`, plus `packages: write` from a caller that pushes |
| `ci.yml` | push to `main`, pull request | `checks`; on a pull request `build-images` (no push, beside the checks); on `main` `publish-images` (after `checks`, tag = the commit SHA) | `contents: read`; `packages: write` on `publish-images` only |
| `release.yml` | push of a `v*` tag | `version` (the tag's form), `checks`, `publish-images` (tag = the version), `release` | `contents: read`; `packages: write` on `publish-images`, `contents: write` on `release` |

Every action is pinned to a full commit SHA with its version in a
comment, as the existing workflows are, and the `github-actions`
ecosystem in Dependabot keeps them current.

## Decisions

### 1. One reusable build, with buildx

`images.yml` takes a `tag` and a `push` input and runs
`docker/build-push-action` once per image, for `linux/amd64,linux/arm64`,
from the same Dockerfiles the Makefile uses. Each image gets the OCI
labels `org.opencontainers.image.source`
(`https://github.com/turnip-sh/turnip`), `.revision` (the commit SHA) and
`.version` (the tag). The source label links each package to the
repository on its first publish, which gives the repository's workflows
write access to it. The GitHub Actions cache backs the builds. A
`.dockerignore` admits only the Go module and its sources to the build
context, and the image job's checkout keeps no git credentials, so no
credential or untracked file reaches a layer the cache keeps.

- **Alternative considered:** keeping goreleaser for releases, with its
  multi-platform image support, and buildx for `main`. **Rejected
  because:** two build paths for the same images drift apart, and a
  release would be the first time one of them runs. goreleaser's other
  work (the release itself, the notes) is one `gh release create
  --generate-notes`; `.goreleaser.yaml` goes.
- **Alternative considered:** `ko`. **Rejected because:** it replaces
  the Dockerfiles that Dependabot already tracks, and the Runner image
  needs `git` from a distribution's packages, which `ko`'s model makes
  awkward.

### 2. Go cross-compiles; only the Runner's package install is emulated

Both Dockerfiles' build stage runs on the build platform
(`FROM --platform=$BUILDPLATFORM`) and compiles with `GOOS=$TARGETOS`
and `GOARCH=$TARGETARCH`, so Go never runs under emulation. The Server's
final stage has no `RUN`; the Runner's `apk add git ca-certificates`
runs on the target platform, so `images.yml` sets up QEMU for it.

- **Alternative considered:** native `arm64` runners, one build per
  architecture, merged into one manifest afterward. **Rejected
  because:** it adds a merge job and a second runner type for one
  emulated package install.

### 3. Pull requests build beside the checks; `main` publishes after them

On a pull request, `build-images` runs alongside `checks`, so a build
that fails for one architecture fails the pull request as early as
possible. On `main`, `publish-images` needs `checks`: nothing is
published from a commit whose checks failed.

- **Alternative considered:** one images job that always needs
  `checks` and pushes only on `main`. **Rejected because:** it serializes
  every pull request's feedback behind the checks, to save a few lines of
  workflow.

### 4. A published tag is never pushed again

GHCR does not make tags immutable, so `images.yml` reads each image's
tag before pushing (`docker buildx imagetools inspect`). A tag that
exists must name a build of the same commit (its
`org.opencontainers.image.revision` label): then the push is skipped, as
on a re-run; naming another commit, as a re-pushed version tag would, it
fails the job. Only "not found", or the denial ghcr gives for a package
not yet created, counts as absent; any other failure is retried, then
fails the job rather than risk replacing a tag. Each image is checked on
its own, so a run that published one image and failed before the other
completes on a re-run.

- **Alternative considered:** pushing every time. **Rejected because:**
  builds are not reproducible, so a re-run would give a tag a new digest
  and break the specs' "a tag names one build".

### 5. Releases check their tag's form first

`release.yml` triggers on `v*`, and its first job checks the tag against
`^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$`. Any other tag (`v0.1`,
`v1`, `version-x`) fails the run before anything builds, so a partial
version can never be published. The `release` job renders the release
overlay with its placeholder replaced by the version, then runs
`gh release create <tag> --generate-notes` (a pre-release when the tag
has a suffix), attaching `turnip-install.yaml`.

### 6. The base and the release overlay name a placeholder

`deploy/base` runs `ghcr.io/turnip-sh/turnip/server:pin-a-tag`, and the
release overlay's `images:` entry carries the same placeholder, which
the `release` job replaces (the `sed` it does today, on a new string).
`pin-a-tag` is never published, so an operator who forgets to pin sees
it in the pull error. The kind overlay keeps `dev`, built and loaded
locally by `make test-kind`.

### 7. A test keeps image references honest

A Go test under `test/` (beside `test/style`) reads every tracked file
outside `openspec/changes/archive/` and `.kiro/`, and fails on:

- a reference to `ghcr.io/turnip-sh/turnip/server` or `/runner` whose
  tag is not a full commit SHA, a version tag, `pin-a-tag`, a
  documentation placeholder (`<tag>`, `<version>`, `<commit sha>`), or
  `dev` outside the kind overlay and the Makefile;
- any of `ghcr.io/ivanvc`, `docker.io/ivan/`, `github.com/ivanvc/turnip`
  or `turnip.ivan.vc`.

It runs in `go test ./...`, so CI holds the line after this change.

### 8. Workflows are linted before they run

`actionlint` joins `tools/go.mod`, run as
`go tool -modfile=tools/go.mod actionlint` by a new `make
workflows-check`, which `checks.yml` runs. A workflow cannot be run
locally, and a mistake in a publish job would otherwise surface only on
the first push to `main` after the merge.

- **Alternative considered:** relying on the first run. **Rejected
  because:** the publish path runs only after a merge, so its first
  failure lands on `main`.

### 9. The Makefile builds what CI builds

`IMAGE_REPO ?= ghcr.io/turnip-sh/turnip` and `TAG ?=` the full SHA of
`HEAD`. `docker-build` builds both images for the local platform and
loads them; `docker-push` builds both architectures with buildx and
pushes `$(IMAGE_REPO)/server:$(TAG)` and `/runner:$(TAG)`, refusing a
working tree that differs from `HEAD` and a tag that already exists, so a
manual push can neither move a tag CI published nor give a commit's tag
to code the commit does not hold. `test-kind`
builds and loads `$(IMAGE_REPO)/server:dev` and `/runner:dev`.

### 10. The module path and the names move mechanically

`go mod edit -module github.com/turnip-sh/turnip` (and `tools/go.mod`'s
`github.com/turnip-sh/turnip/tools`), every import rewritten, the
proto's `go_package` changed and `buf generate` re-run. The label and
audience constants in `internal/jobs` become `turnip.sh/operation-id`,
`turnip.sh/project`, `turnip.sh` and `turnip.sh/clone`; every reader
already uses the constants. Documentation, `SECURITY.md` and manifests
name `github.com/turnip-sh/turnip`; the operator docs gain the upgrade
note that an Operation running across this upgrade fails and must be run
again.

### 11. `AGENTS.md`, a local `CLAUDE.md`, `CODEOWNERS`, `CONTRIBUTING.md`

| File | Tracked | Content |
|---|---|---|
| `AGENTS.md` | yes | today's `CLAUDE.md`, worded for any agent or person: what turnip is, commands, the git rule, the public-repository rule, writing style, where documentation goes, architecture, spec-driven development |
| `CLAUDE.md` | no, ignored as `/CLAUDE.md` | the single line `@AGENTS.md`, which Claude Code reads as an import |
| `.github/CODEOWNERS` | yes | `* @ivanvc` |
| `CONTRIBUTING.md` | yes | setup (`.tool-versions`), how a change moves through OpenSpec (one artifact at a time, each reviewed), pull requests and review, and a pointer to `AGENTS.md` for the rules |

The git rule becomes: an agent never commits, stages, pushes, merges,
rebases, tags or rewrites history, whoever runs it; a person does, after
reviewing what the agent generated. `docs/development/README.md` links to
`AGENTS.md`, which also fixes its link to a file that was never
committed.

- **Alternative considered:** a team (`@turnip-sh/maintainers`) as code
  owner. **Rejected because:** with the collaborator in the team, their
  own approval would satisfy the code-owner review on their own pull
  requests; a team can replace the owner later.

## Verification

| What | How |
|---|---|
| The move | `go build ./...`, `make test`, `make lint`, and `buf generate` leaving no diff, after the rename |
| The images | `docker buildx build --platform linux/amd64,linux/arm64` of both Dockerfiles succeeds locally; each image runs under `--platform linux/arm64` (both exit naming their missing required variables, which shows the binary runs on that architecture) |
| The workflows | `make workflows-check` (actionlint) passes in CI on the pull request; the pull request's `build-images` job builds both images for both architectures |
| Image references | the Decision 7 test, plus `make manifests-check` and `make test-kind` with the renamed `dev` images |
| Labels and audiences | `internal/jobs` and `internal/runnerauth` tests on the new constants, including a token with the former audience refused |
| End to end | the first push to `main` after the merge; `docker buildx imagetools inspect` shows both platforms under each tag |

## Risks / Trade-offs

- [Packages start private, so the pilot cannot pull them] → the owner
  makes both public after their first publish; until then a pull secret
  works.
- [Branch protection's required check names change, since the checks
  move into a called workflow] → the owner picks the new names when
  protecting `main`, after the first run shows them: the checks job and
  both `build-images` legs, so a build failing on one architecture blocks
  the merge.
- [A version tag on a commit never merged to `main` publishes once its
  checks pass] → a tag ruleset limiting who may push `v*` tags, an owner
  setting.
- [QEMU makes the Runner's `arm64` build slower] → only its package
  install is emulated; the Actions cache keeps that layer between runs.
- [An Operation running across the upgrade fails] → the labels and
  audiences change at once, by design; upgrade with nothing running.
- [The release path first runs on a real version, since no
  pre-release is pushed to try it] → it publishes through the same
  `images.yml` every push to `main` runs; only the tag check and the
  `release` job are new, and `actionlint` and the tag check's own test
  cover them beforehand.
- [GitHub's redirect from `ivanvc/turnip` stops if a new repository
  takes that name] → nothing will; and the module path, images and docs
  no longer depend on the redirect.

## Migration Plan

None in code, being pre-1.0; the owner's steps, in order:

1. Transfer `ivanvc/turnip` to `turnip-sh`, and point this clone's
   `origin` at `git@github.com:turnip-sh/turnip.git`.
2. Merge this change. Its first push to `main` publishes both images
   under the merge commit's SHA.
3. Make both packages public; add the collaborator; protect `main`
   (pull requests only, the new check names required, a code owner's
   review required).
4. Move the pilot to the new images and labels with no Operation
   running, pinned to a commit SHA.
