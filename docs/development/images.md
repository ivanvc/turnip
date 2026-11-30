# Building and publishing the images

> **For developers**: how turnip's two container images are built and
> published. Operators who pin them: see
> [Pinning the images](../operating/deployment.md#pinning-the-images).

turnip publishes `ghcr.io/turnip-sh/turnip/server` and
`ghcr.io/turnip-sh/turnip/runner`, each for `linux/amd64` and
`linux/arm64`. Both images always carry the same tag, and no tag moves:
there is no `latest` and no `main`.

## The workflows

All of them live in `.github/workflows/`. `images.yml` is the one place
that builds and pushes; the others call it.

| Workflow | Runs on | Images |
|---|---|---|
| `ci.yml` | a pull request to `main` | built for both architectures, not pushed |
| `ci.yml` | a push to `main`, after the checks pass | pushed under the commit's full SHA |
| `release.yml` | a `v*` tag, after the tag is checked to be `vX.Y.Z` (an optional `-suffix` is allowed) and the checks pass | pushed under the tag, then a GitHub Release is created with the rendered `turnip-install.yaml` |
| `checks.yml` | called by the two above | tests, lint, docs and manifest checks |
| `images.yml` | called by the two above | builds both images, pushes when asked |

A tag that is already published is never pushed again: builds are not
reproducible, so a second push would give the tag a new digest.

## Building by hand

```sh
make docker-build   # both images, local platform, loaded into Docker
make docker-push    # both images, amd64 and arm64, pushed (needs a registry login)
```

`IMAGE_REPO` defaults to `ghcr.io/turnip-sh/turnip` and `TAG` to the full
SHA of `HEAD`. Override them for a local build, for example
`make docker-build IMAGE_REPO=localhost/turnip TAG=dev`. `docker-push`
needs a buildx builder that supports multi-platform builds. The workflows
are the normal way to publish; reach for `docker-push` only for a one-off.

## Checking the workflows

```sh
make workflows-check   # actionlint over .github/workflows
```
