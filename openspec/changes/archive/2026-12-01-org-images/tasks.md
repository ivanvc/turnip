# Tasks

Implementation needs nothing else in flight, since task 1.1 rewrites
every Go file; merging needs the repository transferred to `turnip-sh`
first (owner step 1, below), since publishing to
`ghcr.io/turnip-sh` runs from the organization's repository.

**The checkpoint that matters is task 7.1.** No workflow can run before
the pull request exists, and the publish path runs only after the
merge. Building both images for both architectures from the
cross-compiling Dockerfiles, and running each under `linux/arm64`, is
the closest local proof that what `images.yml` builds will build and
run; `actionlint` (task 4.1) covers the workflows' own mistakes.

Within a wave, tasks touch disjoint files, and no two tasks edit Go
files at once. After wave 3, a review on the main model reads the whole
change against its deltas and design, and a fix pass applies what it
finds, before the checkpoints.

## 1. The move (`go.mod`, every Go file, `proto/`)

- [x] 1.1 The module path becomes `github.com/turnip-sh/turnip`, as
  design Decision 10 states: `go.mod`, `tools/go.mod`
  (`github.com/turnip-sh/turnip/tools`), every import, and the proto's
  `go_package`, then `buf generate`. Nothing else changes in Go. Verify:
  `go build ./...`, `go vet ./...`, `go test -race ./...`, `buf
  generate` leaving no further diff, and `git grep github.com/ivanvc/turnip
  -- '*.go' '*.mod' '*.proto'` finds nothing
- [x] 1.2 The label and audience constants in `internal/jobs` become
  `turnip.sh/operation-id`, `turnip.sh/project`, `turnip.sh` and
  `turnip.sh/clone`, and every test expecting the former values follows.
  Verify: `go test -race ./internal/jobs/... ./internal/rpc/...
  ./internal/runnerauth/...`; a test that a token whose audience is
  `turnip.ivan.vc` is refused as `Unauthenticated`; `git grep
  turnip.ivan.vc -- '*.go'` finds nothing
  - _Deltas: runner-job (One Job per Operation), runner-security (Runner
    identity token, Every RPC is authenticated and bound to one
    Operation, Plaintext Runner channel)_

## 2. The images (`build/`, the Makefile)

- [x] 2.1 Both Dockerfiles cross-compile, as design Decision 2 states
  (the build stage on `$BUILDPLATFORM`, `GOOS=$TARGETOS`,
  `GOARCH=$TARGETARCH`; the final stages unchanged), and the Makefile
  builds what CI builds (Decision 9): `IMAGE_REPO ?=
  ghcr.io/turnip-sh/turnip`, `TAG` defaulting to the full SHA of
  `HEAD`, `docker-build` loading both images for the local platform,
  `docker-push` pushing both architectures with buildx, and `test-kind`
  building and loading `$(IMAGE_REPO)/server:dev` and `/runner:dev`.
  Verify: `make docker-build` succeeds; `make -n docker-push` shows
  `ghcr.io/turnip-sh/turnip/server:<40-character sha>` and no other
  registry
  - _Deltas: published-images (Two images under the project), deployment
    (Images)_

## 3. The manifests (`deploy/`)

- [x] 3.1 The base runs `ghcr.io/turnip-sh/turnip/server:pin-a-tag`, the
  release overlay's `images:` entry carries the same placeholder, and the
  kind overlay names `ghcr.io/turnip-sh/turnip/server:dev` and
  `TURNIP_RUNNER_IMAGE=ghcr.io/turnip-sh/turnip/runner:dev`, as design
  Decision 6 states. Verify: `make manifests-check`; `kubectl kustomize
  deploy/base` shows `pin-a-tag`; rendering the release overlay with the
  placeholder replaced by `v0.0.0-test` shows that tag
  - _Deltas: deployment (Kustomize base, Overlays and release manifest)_

## 4. The workflows (`.github/workflows/`, `tools/go.mod`, the Makefile)

- [x] 4.1 As the design's "The workflows" table and Decisions 1, 3, 4, 5
  and 8 state: `checks.yml` (today's CI job, called only, plus a `make
  workflows-check` step), `images.yml` (called only; both images for
  `linux/amd64,linux/arm64` with buildx and QEMU, the OCI labels, the
  Actions cache, and each image skipped when its tag already exists),
  `ci.yml` (`checks`; `build-images` beside it on pull requests;
  `publish-images` after it on `main`, tagged with the commit SHA), and
  `release.yml` (the tag's form checked first, then `checks`,
  `publish-images` with the version, and `release`: the overlay
  rendered with the version and `gh release create --generate-notes`,
  a pre-release for a suffixed tag, attaching `turnip-install.yaml`);
  `packages: write` only on publishing jobs, `contents: write` only on
  `release`; every action pinned to a full commit SHA; `.goreleaser.yaml`
  removed; `actionlint` added to `tools/go.mod` behind `make
  workflows-check`. Verify: `make workflows-check` passes; `go tool
  -modfile=tools/go.mod actionlint` reports nothing; the tag check
  accepts `v0.1.0` and `v0.1.0-rc.1` and refuses `v0.1`, `v1` and
  `v0.1.0.1` (a test of the expression, or a shell check run locally)
  - _Deltas: published-images (A push to main publishes its commit, A
    pull request builds without publishing, A release publishes its
    version, No tag that moves, Both architectures)_

## 5. Image references (`test/`)

- [x] 5.1 The Decision 7 test: every tracked file outside
  `openspec/changes/archive/` and `.kiro/` is read; a reference to
  `ghcr.io/turnip-sh/turnip/server` or `/runner` whose tag is not a full
  commit SHA, a version tag, `pin-a-tag`, a documentation placeholder
  (`<tag>`, `<version>`, `<commit sha>`) or `dev` in the kind overlay or
  the Makefile fails it, as does any `ghcr.io/ivanvc`, `docker.io/ivan/`,
  `github.com/ivanvc/turnip` or `turnip.ivan.vc`. Verify: it passes on
  the tree, and fails when a `:latest` reference or an old name is
  added to a scratch copy of a doc
  - _Deltas: published-images (Two images under the project, No tag that
    moves)_

## 6. Documentation and the project files

- [x] 6.1 Every documentation page, `README.md` and `SECURITY.md` names
  `github.com/turnip-sh/turnip` and the new images; the operator docs
  say how to pin both images to a commit tag and a version tag and how
  to find each (with `pin-a-tag` in the base explained), and carry the
  upgrade note that an Operation running while the Server upgrades
  across this change fails and must be run again. `docs/development/README.md`
  is left to task 6.2. Verify: `make docs-check`; `git grep -n
  "ivanvc\|turnip.ivan.vc\|docker.io/ivan" -- '*.md' ':!openspec/changes/archive'
  ':!.kiro'` finds only `docs/development/README.md` and the openspec
  change's own text
  - _Deltas: published-images (Pinning is documented), deployment
    (Kustomize base, Overlays and release manifest)_
- [x] 6.2 The project files, as design Decision 11 states: `AGENTS.md`
  from today's `CLAUDE.md`, worded for any agent or person, with the git
  rule covering every agent whoever runs it and the old names updated;
  the local `CLAUDE.md` reduced to `@AGENTS.md` and ignored as
  `/CLAUDE.md`; `.github/CODEOWNERS` with `* @ivanvc`; `CONTRIBUTING.md`
  (setup, the OpenSpec flow one artifact at a time, pull requests and
  review, `AGENTS.md` for the rules); `docs/development/README.md`
  linking to `AGENTS.md`. Verify: `make docs-check`; `git check-ignore
  CLAUDE.md` names `.gitignore`; `AGENTS.md` keeps every section of
  today's `CLAUDE.md`

## 7. Checkpoint: the images on both architectures

- [x] 7.1 `docker buildx build --platform linux/amd64,linux/arm64` of
  both Dockerfiles succeeds; each image, built for `linux/arm64` and
  loaded, runs under `--platform linux/arm64` and exits naming its
  missing required variables. Verify: the commands and their output,
  recorded here
- [x] 7.2 `make test-kind` passes with the renamed `dev` images, every
  check run and none skipped (`GOFLAGS="-v -count=1"`)

## 8. Final checkpoint

- [x] 8.1 `go build ./...`, `gofmt -l ./internal ./cmd ./test` clean,
  `go vet ./...`, `make test`, `make lint`, `make manifests-check`,
  `make workflows-check`, and `buf generate` leaves no diff
- [x] 8.2 Every scenario in the deltas maps to a test, a workflow step
  or a doc change; `openspec validate org-images --strict` passes;
  `openspec/roadmap.md` shows the change as implemented
- [x] 8.3 An intermittent failure is recorded here with its full
  output, not rerun away

## Repository owner steps

Not in the graph:

1. Transfer `ivanvc/turnip` to `turnip-sh`, and point this clone's
   `origin` at `git@github.com:turnip-sh/turnip.git`.
2. Review and merge this change; the merge's push to `main` publishes
   both images under its commit SHA.
3. Make both packages public; add the collaborator; protect `main`
   (pull requests only, a code owner's review required, and the new
   check names required: the checks job and both `build-images` legs);
   optionally, a tag ruleset limiting who may push `v*` tags.
4. Move the pilot to the new images and labels with no Operation
   running, pinned to a commit SHA.

## Task Dependency Graph

```json
{
  "waves": [
    { "id": 0, "name": "Module path, images, manifests and project files", "model": "Sonnet", "effort": "medium", "tasks": ["1.1", "2.1", "3.1", "6.2"] },
    { "id": 1, "name": "Workflows", "model": "Opus", "effort": "medium", "tasks": ["4.1"] },
    { "id": 2, "name": "Labels and docs", "model": "Sonnet", "effort": "medium", "tasks": ["1.2", "6.1"] },
    { "id": 3, "name": "Reference test", "model": "Sonnet", "effort": "medium", "tasks": ["5.1"] },
    { "id": 4, "name": "Both architectures and kind", "model": "Sonnet", "effort": "low", "tasks": ["7.1", "7.2"] },
    { "id": 5, "name": "Final checkpoint", "model": "Opus", "effort": "medium", "tasks": ["8.1", "8.2", "8.3"] }
  ]
}
```

## Deviations recorded at implementation

- 2026-11-29: Not implementation; ordering. Implementation began before
  the transfer, which only the merge needs. `turnip-sh/turnip` already
  exists as an empty repository (created 2026-11-26), which blocks
  transferring `ivanvc/turnip` under the same name: the owner deletes
  the empty one, then transfers.
- 2026-11-29: Wave 0. Task 3.1's image rename broke
  `test/manifests/twopass_test.go`, which set and expected the old
  Server image; its kustomization and assertion now name
  `ghcr.io/turnip-sh/turnip/server`. The `test/manifests/testdata`
  fixtures set `TURNIP_RUNNER_IMAGE` to the old Runner image at
  `latest`, now `ghcr.io/turnip-sh/turnip/runner:v9.9.9` (a version
  tag, as the two-pass test uses), and the kind secrets test's Runner
  image is `ghcr.io/turnip-sh/turnip/runner:dev`; task 5.1 therefore
  also allows `dev` in kind tests (`test/load/*_kind_test.go`). Task
  2.1: `docker-push` builds for itself rather than depending on
  `docker-build`. Task 6.2: the git section is titled "Git is a
  person's"; `AGENTS.md` carries no em dash, so the writing-style rule
  names the characters by code point and drops its quoted GitHub status
  example.
- 2026-11-29: Task 4.1. `images.yml` declares no permissions: a called
  workflow cannot exceed its caller's, so it inherits `packages: write`
  from `publish-images` and stays read-only for `build-images`. Both
  images are a matrix with `fail-fast: false`, so each succeeds or fails
  on its own. The `release` job fails if the placeholder was not
  replaced, and marks a tag with a suffix as a pre-release. The called
  checks job shows as "checks / checks" in required checks. AGENTS.md's
  CI sentence also gained `make manifests-check`, which CI already ran.
  Actions already pinned were kept at their versions for Dependabot to
  update; `docker/setup-qemu-action` v4.4.0 and
  `docker/build-push-action` v7.4.0 are new.
- 2026-11-29: Wave 2. No task covered the old Runner image in Go test
  fixtures (`internal/jobs`, `internal/orchestrator`,
  `internal/runnerauth`) or the Buf module name in `proto/buf.yaml`;
  they now read `ghcr.io/turnip-sh/turnip/runner` (a fixture tagged
  `test` becomes `v0.0.0-test`, a version tag the reference test
  accepts) and `buf.build/turnip-sh/turnip`. Task 6.1 documented
  building and publishing in a new `docs/development/images.md`, linked
  from `docs/README.md`, and dropped the deployment page's
  `releases/latest/download` example, a reference that moves.
- 2026-11-29: Task 5.1. The test reads `git ls-files`, so files not yet
  committed are checked once they are. Besides the design's forms it
  accepts `vX.Y.Z`, the documentation's release placeholder (as the
  deployment spec writes it; never a real tag), a tag written as a
  template or shell expression (`${{ ... }}`, `$TAG`), and `dev` in
  kind tests too. It skips `openspec/` entirely (history, open changes
  describing the move, and main specs that keep the old names until this
  change is archived), `.kiro/`, and `turnip.ivan.vc` in the one test
  that presents the former audience.
- 2026-11-29: Review and fix pass (after wave 3, two lenses on the main
  model). Fixed: (1) `COPY . .` put the checkout's `.git` (holding the
  job's token in CI) into a builder layer the Actions cache keeps; a
  `.dockerignore` now admits only `go.mod`, `go.sum`, `cmd` and
  `internal`, and the image job's checkout keeps no credentials. (2)
  `make docker-push` could re-push a commit tag CI had published, or
  label uncommitted code with a commit's SHA; it refuses a dirty tree
  and an existing tag. (3) `images.yml` counted any failed read as "tag
  absent"; only "not found" or ghcr's denial for a package not yet
  created does now, other failures are retried and then fail, and an
  existing tag naming another commit fails the job. (4) Tests: the
  label and audience values are asserted literally; the release
  workflow's tag expression is read from `release.yml` and checked; the
  reference test also catches an image used with no tag; a test case
  meant as "the report audience's parent" uses `sh`. (5) Docs:
  `AGENTS.md` names `checks.yml` and `release.yml` for the kubectl pin;
  `CONTRIBUTING.md` no longer claims `AGENTS.md` lists every command and
  points to it for the checks; the deployment page shows pinning a
  commit (the base's `?ref=` and both images) and says a push publishes
  once its checks pass; `.gitignore` drops goreleaser's `/dist/` and
  `/dist-manifests/`. Not changed, noted: `setup-qemu-action` and
  `setup-buildx-action` pull their default helper images by tags that
  move (tools, not turnip's images).
- 2026-11-29: Task 7.1. Both images built for `linux/amd64,linux/arm64`
  with the `.dockerignore` in place; the `arm64` builder stage
  cross-compiled (`[linux/amd64->arm64 builder 6/6] RUN CGO_ENABLED=0
  GOOS=linux GOARCH=arm64 go build`). This host has no `arm64` binfmt
  handler, and registering one is a privileged change to the host, so
  instead of `docker run --platform linux/arm64` each `arm64` image was
  exported as an OCI layout and its binary run in a `linux/arm64` Alpine
  stage under BuildKit's own emulation: `uname -m` printed `aarch64`;
  the Server exited with `orchestrator: missing required environment
  variable(s): TURNIP_GITHUB_WEBHOOK_SECRET, TURNIP_REDIS_ADDR, ...`, the
  Runner with `runner: missing required environment variable(s):
  TURNIP_SERVER_ADDR, TURNIP_OPERATION_ID, ...` (no `TURNIP_BASE_SHA`,
  now optional).
- 2026-11-29: Tasks 7.2 and 8. `make test-kind` passed with the renamed
  `dev` images: 12 tests and subtests, none skipped (`ok
  github.com/turnip-sh/turnip/test/load 137.858s`). The final gate
  passed: build, gofmt, vet (also with the `kind` tag), `make test`
  (0 link errors, the race suite), `make lint` (0 issues), `make
  manifests-check` (8 of 8 valid), `make workflows-check`, and `buf
  generate` adding nothing past the module path. Scenarios that only a
  workflow run can show (a merge publishes, a failing check publishes
  nothing, a release) are checked by actionlint and the release tag
  test until the first push to `main` after the merge. No intermittent
  failure was seen.
- 2026-12-01: After the merge, CI failed on its first runs (Dependabot
  pull requests), on Go 1.27.4, which the merge commit adopted in
  `go.mod` and both Dockerfiles. Fixed: (1) the Runner Dockerfile's
  build stage had lost its `AS builder` with the base image bump, so
  `COPY --from=builder` pulled an image named `builder`. (2)
  `test/images` read its own source once it was tracked; it skips
  `test/images/`, whose cases spell out every refused name and tag. (3)
  The lock read back a delete after a 0 reply, so two callers releasing
  one Lock both reported the release (`TestApply_ConcurrentReleaseHasOneWinner`,
  which runs only against CI's Redis); only a set is read back now. (4)
  The fake Runner kept polling and reporting after its test returned, so
  a test that did not wait for it (`TestHandleIssueComment_SequentialCommandsOrdered`)
  panicked; it stops once the test's context ends. (5) The pinned-flow
  test read the push's refused plan's Outcome before it was recorded; it
  polls. (6) The rpc test helper returned a send's `io.EOF` instead of
  the stream's refusal status (`TestInterceptor_RefusesMalformedCredentials`);
  it reads the status as gRPC documents. `.tool-versions` follows to
  `golang 1.27.4`. Verified with Go 1.27.4 and a real Redis: the whole
  suite, the flaky tests repeated (the orchestrator package 10 times,
  the interceptor test 100 times on one and four CPUs), lint,
  workflows-check, proto freshness, manifests, docs links, and both
  images for both architectures.
- 2026-12-01: The push of `8a37f66` failed CI on
  `TestHA_PlanAndApplyAcrossInstancesMatchSingleInstance` (real Redis
  only). The gRPC-driving fake Runner reported the moment its Job was
  created, before the dispatcher recorded the Job's name, so a plan whose
  result won that race read no image digest and its apply was refused;
  the record update's compare-and-set made losing it likelier. It now
  waits for the record to carry the Job's name, as the plain fake
  already did and as a real Runner must. Waiting made a second race
  visible (`TestIntegration_AutoPlanFlowEndToEnd`: the fake still
  streaming when its test's cleanup closed the connection); the fake no
  longer asserts once its test has ended. Verified on Go 1.27.4 with a
  real Redis: the HA and integration tests 240 times on one and four
  CPUs, and `go test -race ./...` three times with packages in parallel,
  as CI runs it.
