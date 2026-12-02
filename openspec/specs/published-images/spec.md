# published-images Specification

## Purpose
Which images turnip publishes, when, under which tags and for which architectures, so an operator can pin exactly the build they run and know it can never change underneath them.

## Requirements

### Requirement: Two images under the project
turnip SHALL publish exactly two images, `ghcr.io/turnip-sh/turnip/server` and `ghcr.io/turnip-sh/turnip/runner`. Every reference to a turnip image, in `deploy/`, the release configuration, the Makefile and the documentation, SHALL use those names, and the Makefile's image targets SHALL default to them, naming no other registry.

#### Scenario: Naming the Runner image
- **WHEN** an operator sets `TURNIP_RUNNER_IMAGE` for a published build
- **THEN** it names `ghcr.io/turnip-sh/turnip/runner:<tag>`

#### Scenario: Building with the Makefile's defaults
- **WHEN** the owner runs the Makefile's image push target without overriding the registry
- **THEN** it pushes to `ghcr.io/turnip-sh/turnip/server` and `ghcr.io/turnip-sh/turnip/runner`, and to nothing else

### Requirement: A push to main publishes its commit
When a commit is pushed to `main`, CI SHALL publish both images under the commit's tag: its full 40-character SHA, never a shortened one. It SHALL publish only after every check CI runs on that commit (the build, the documentation links, the tests, the lint, the generated code's freshness and the manifests) has passed.

#### Scenario: A merge publishes
- **WHEN** a pull request is merged as commit `0123456789abcdef0123456789abcdef01234567` and its checks pass
- **THEN** `ghcr.io/turnip-sh/turnip/server:0123456789abcdef0123456789abcdef01234567` and `ghcr.io/turnip-sh/turnip/runner:0123456789abcdef0123456789abcdef01234567` exist

#### Scenario: A failing check publishes nothing
- **WHEN** a commit pushed to `main` fails its tests
- **THEN** no image is published for it

### Requirement: A pull request builds without publishing
A pull request SHALL build both images for every architecture they are published for, and SHALL fail when either build fails for any of them. It SHALL publish nothing.

#### Scenario: A build that fails on one architecture
- **WHEN** a pull request's change builds for `linux/amd64` but not for `linux/arm64`
- **THEN** the pull request's checks fail, before it can be merged

#### Scenario: A pull request publishes nothing
- **WHEN** a pull request's images build
- **THEN** no image is published under any tag

### Requirement: A release publishes its version
When a version tag is pushed (`v<major>.<minor>.<patch>`, with an optional pre-release suffix such as `v0.1.0-rc.1`), both images SHALL be published under that tag exactly as written, once the tagged commit's checks pass, and the GitHub Release SHALL attach the install manifest, which runs the Server image of that version (see the `deployment` capability).

#### Scenario: A release
- **WHEN** the tag `v0.1.0` is pushed on a commit whose checks pass
- **THEN** `ghcr.io/turnip-sh/turnip/server:v0.1.0` and `ghcr.io/turnip-sh/turnip/runner:v0.1.0` exist, and the release's `turnip-install.yaml` runs `ghcr.io/turnip-sh/turnip/server:v0.1.0`

#### Scenario: A pre-release
- **WHEN** the tag `v0.1.0-rc.1` is pushed
- **THEN** both images are published under `v0.1.0-rc.1`, and no other tag

### Requirement: No tag that moves
Nothing SHALL publish a tag that can later name a different build: not `latest`, not `main`, not a partial version such as `v0.1`. Every image reference in `deploy/` and the documentation SHALL be a commit tag, a version tag, a placeholder the reader replaces, or a tag only ever built locally (the kind overlay's `dev`), never a published tag that moves.

#### Scenario: After a release
- **WHEN** `v0.1.0` has been released
- **THEN** neither image has a `latest`, `v0`, or `v0.1` tag

#### Scenario: Reading the manifests
- **WHEN** a reader looks for an image reference in `deploy/` or the documentation
- **THEN** each is a commit tag, a version tag, a placeholder, or the kind overlay's local `dev`

### Requirement: Both architectures
Every published image SHALL be one multi-architecture image for `linux/amd64` and `linux/arm64` under each of its tags, so one reference runs on either.

#### Scenario: An arm64 node
- **WHEN** a cluster's nodes are `linux/arm64` only
- **THEN** both images, under any published tag, run on them

### Requirement: Pinning is documented
The operator documentation SHALL say how to pin a deployment to a commit tag and to a version tag, for both the Server image and `TURNIP_RUNNER_IMAGE`, and how to find the tag for a given commit or release.

#### Scenario: Deploying a commit
- **WHEN** an operator wants to run the build of a commit on `main`
- **THEN** the documentation shows the commit's full SHA as the tag of both images, and where to set each
