## MODIFIED Requirements

### Requirement: Clone credential scope
The Server SHALL mint the clone credential as a GitHub App installation token at the moment the Runner asks for it, never at dispatch, with only the `contents: read` permission. Its repository scope SHALL be the set computed at dispatch from the resolved submodule mode: under `none`, the Operation's repository alone; under `top-level`, that repository plus every repository named by a `url` in `.gitmodules` at the commit the Operation checks out (the head for a plan, the plan's commit for a mutating command; see the `checkout` capability) that is relative, or on the same host and owner as the Operation's repository; under `recursive`, or when `.gitmodules` exists but cannot be read, every repository the installation covers (permissions still `contents: read`). Submodules on another host or owner SHALL be left out of the scope. When GitHub rejects the scoped mint, the Server SHALL NOT fall back to a broader token; the fetch fails.

#### Scenario: Same-owner submodule included
- **WHEN** an Operation on `example/web` runs with `top-level` submodules and `.gitmodules` names `../api.git` and `https://github.com/other/lib.git`
- **THEN** the credential covers `web` and `api` only, with `contents: read`

#### Scenario: Recursive mode widens repositories only
- **WHEN** the resolved submodule mode is `recursive`
- **THEN** the credential covers every repository of the installation, still with `contents: read` only

#### Scenario: Mint rejected
- **WHEN** GitHub refuses to mint a token for the computed scope
- **THEN** the Runner receives no credential and the clone fails rather than proceeding with an unscoped token

#### Scenario: A mutating command reads its plan's .gitmodules
- **WHEN** an apply runs the plan made at commit A with `top-level` submodules, A's `.gitmodules` names `../shared.git`, and the head's names none
- **THEN** the credential covers `web` and `shared`
