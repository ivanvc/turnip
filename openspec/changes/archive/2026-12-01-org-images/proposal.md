# Proposal

## Why

turnip's images have never been published. The repository owner builds
and pushes them by hand, and the release workflow, which would publish
on a version tag, has never run because no tag has been pushed.

The project now has a GitHub organization, `turnip-sh`, and is gaining
a second contributor. Moving everything that names the project there in
one change, before anything is published, means no image, label or
install ever carries the old name and nothing needs migrating; and the
rules an agent or a person follows when working on turnip have to live
in the repository, where a contributor finds them, rather than in a
file only the owner has.

This is roadmap Slice 49, carried over from its Kiro draft. The drafted
requirements travel with this change as `kiro-requirements.md` (Kiro's
format, unchanged); where they name `turnip-iac`, this proposal's
`turnip-sh` replaces it, and `turnip.sh` replaces `turnip-iac.github.io`.
Its owner step of pushing a pre-release tag is dropped (2026-11-29).

## What Changes

- **BREAKING** The Go module path becomes `github.com/turnip-sh/turnip`,
  and every link to the repository names it
- The images are `ghcr.io/turnip-sh/turnip/server` and
  `ghcr.io/turnip-sh/turnip/runner`, and every reference uses those
  names; the Makefile defaults to no other registry
- Every push to `main` publishes both images under the commit's full
  SHA, after its build, tests and lint pass. A pull request builds both
  images for every architecture and publishes nothing
- A version tag publishes both images under that version, with the
  install manifest and the GitHub release
- No tag that moves is ever published: not `latest`, not `main`, not a
  partial version. Every image reference in `deploy/` and the
  documentation is a commit tag, a version tag or a placeholder
- Every published image is one multi-architecture image, for
  `linux/amd64` and `linux/arm64`
- **BREAKING** turnip's Job labels use the prefix `turnip.sh/`, and the
  Runner identities' token audiences become `turnip.sh` and
  `turnip.sh/clone` (`turnip.ivan.vc` and `turnip.ivan.vc/clone`
  today). An
  Operation running while the Server is upgraded across this change
  fails and must be run again
- `AGENTS.md` holds the project's rules for anyone working on turnip,
  agent or person (what turnip is, the commands, the git rule, the
  public-repository rule, the writing style, where documentation goes,
  the architecture and the spec-driven workflow), worded for any agent
  rather than one tool. The owner's untracked `CLAUDE.md` is replaced
  by it; a local `CLAUDE.md` may exist only to point to `AGENTS.md`,
  and is ignored by git
- `CODEOWNERS` names the owner for the whole repository, so branch
  protection can require their review on every pull request
- `CONTRIBUTING.md` tells a contributor how to set up, how a change
  goes through OpenSpec (one artifact at a time, each reviewed), how
  pull requests are reviewed, and points to `AGENTS.md` for the rules
  rather than repeating them

## Decisions carried over (2026-09-30)

- **Immutable tags only.** A deployment pins what it runs, and what it
  runs cannot change underneath it.
- **The full commit SHA as the tag**, never a short one, which can
  collide as the repository grows.
- **A path per component under the project** (`turnip-sh/turnip/server`),
  leaving room for anything else the organization hosts.
- **No support for the old labels and audiences during the upgrade**:
  pre-1.0, with one pilot, it would be code kept for one upgrade.

## Decisions (2026-11-25)

- **The organization is `turnip-sh`**, replacing the draft's
  `turnip-iac`, which was never created.
- **The label and audience domain is `turnip.sh`**, which the project
  owns, rather than the organization's `turnip-sh.github.io`.
- **`AGENTS.md`, not `CLAUDE.md`**: one file every agent reads, so a
  contributor's tools follow the same rules as the owner's. Its git
  rule covers every agent, whoever runs it: commits, pushes and history
  are a person's.

## Not in this change

- Signing images and publishing SBOMs: `signed-images`, once images
  are published
- Registries other than GHCR
- A website on `turnip.sh`: the domain is used only as the label and
  audience prefix
- Repository settings: the collaborator's access, branch protection and
  the organization's package settings are owner steps, below

## Capabilities

### New Capabilities
- `published-images`: which images are published, when, under which tags and for which architectures

### Modified Capabilities
- `deployment`: the image names and tags the manifests reference
- `runner-job`: the Job label prefix
- `runner-security`: the Runner identities' audiences, and the label
  that finds a Runner's Job when its identity is checked

`AGENTS.md`, `CODEOWNERS` and `CONTRIBUTING.md` are project files, not
behavior, so they modify no capability.

## Impact

Every Go file (the module path), `go.mod`, `proto/` and the generated
code, `.github/workflows/` (`ci.yml`, `release.yml`), `.goreleaser.yaml`,
the Makefile, `build/`, `deploy/`, `internal/jobs` (labels and
audiences), `internal/runnerauth`, every documentation page that names
an image or the repository, `SECURITY.md`, and the new `AGENTS.md`,
`.github/CODEOWNERS` and `CONTRIBUTING.md`, with `.gitignore` ignoring
`CLAUDE.md` and `docs/development/README.md` linking to `AGENTS.md`.

Repository owner steps, outside the tasks:

1. Transfer `ivanvc/turnip` to `turnip-sh` (first), and point the local
   clone's `origin` at `turnip-sh/turnip`.
2. Let the organization's Actions publish packages, and make both
   packages public after their first publish.
3. Add the collaborator, and protect `main`: pull requests only, the
   CI checks required, and a code owner's review required.

## Dependencies

- **Lands when nothing else is in flight.** It changes the Go module
  path in every file, so it conflicts with any change being implemented
  at the same time; the repository is transferred before this change's
  implementation starts.
- **Overlaps `runner-server-tls`**, which also changes the
  `runner-security`, `runner-job` and `deployment` capabilities.
- **`fix-concurrent-operations`** (committed, not yet archived) also
  modifies `runner-job` and `runner-security`, but no requirement is
  modified by both, so the two archive in either order.
