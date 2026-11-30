# Proposal

## Why

Once `org-images` publishes turnip's images, operators pull the Server
and Runner images from GHCR and run them with real authority: the
Server holds the GitHub App's key, and every Runner holds whatever
cloud credentials its Projects need to change infrastructure. Nothing
lets an operator check that the image they are about to run was built
by turnip's own release workflow from turnip's own repository, or see
what it contains so their scanners can watch it. A registry account
compromised, or a tag pushed by hand, would be indistinguishable from a
real release.

Signatures and SBOMs belong in one change: both are produced in the
same publish step with the same workflow identity, an SBOM is only
worth trusting once it is signed the same way as the image, and an
operator checks both with the same tools from one page.

## What Changes

- Every image the publish workflow pushes, under a commit tag from
  `main` or a version tag, is signed keylessly with the workflow's own
  identity: the signature names the repository and the workflow file
  that built it, and no long-lived signing key exists to leak or rotate
- Every published image carries an SBOM for each of its architectures,
  in SPDX, attached to the image as an attestation signed with the same
  identity
- A pull request's image builds stay unpublished, so nothing they
  produce is signed
- The operator docs say how to verify an image's signature and read its
  SBOM before deploying it, naming the exact identity to expect;
  `SECURITY.md` says how releases are signed

## Not in this change

- Enforcing signatures in a cluster (an admission policy): the
  operator's choice and tooling; the docs give the identity a policy
  would check
- turnip verifying its own Runner image before it creates a Job:
  backlog
- Signing or attesting tool images such as Helmfile's: vendor images,
  which turnip neither builds nor vouches for
- Build provenance (SLSA) attestations, and signing the release's
  install manifest and other assets: backlog
- Failing a build on known vulnerabilities: backlog

## Capabilities

### New Capabilities

### Modified Capabilities
- `published-images` (introduced by `org-images`): every published
  image is signed with the workflow's identity and carries a signed
  SBOM per architecture

## Impact

`.github/workflows/` (the publish and release jobs gain the signing and
SBOM steps and the OIDC token permission they need; with `org-images`,
that is `images.yml`, which `ci.yml` and `release.yml` call),
a page or section in `docs/operating/` on verifying images, and
`SECURITY.md`. No Go code changes.

## Dependencies

- **Depends on `org-images`.** It publishes the images and creates the
  `published-images` capability; and the signing identity names the
  repository, so signing before the transfer to `turnip-sh` would bake
  in the old name. Archived after it.
