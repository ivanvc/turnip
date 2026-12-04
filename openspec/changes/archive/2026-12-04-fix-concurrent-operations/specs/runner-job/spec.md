## MODIFIED Requirements

### Requirement: Runner environment
The `clone` and `runner` containers SHALL both receive these variables: `TURNIP_SERVER_ADDR` (from the Server's `TURNIP_RUNNER_SERVER_ADDR`), `TURNIP_OPERATION_ID`, `TURNIP_PROJECT_NAME`, `TURNIP_PROJECT_DIR`, `TURNIP_TOOL`, `TURNIP_TOOL_VERSION` (the tag the Project's `uses:` names), `TURNIP_OPERATION`, `TURNIP_REPO_URL`, `TURNIP_COMMIT_SHA` (the commit to check out), `TURNIP_BASE_SHA` (the base branch commit to merge into it, empty when the pull request names no base branch; see the `checkout` capability), `TURNIP_TOOL_CONFIG` (the Project's `with:` as JSON), `TURNIP_EXTRA_ARGS` (JSON array), `TURNIP_PLAN_DATA` (base64), `TURNIP_WORKSPACE_DIR=/turnip/src` and `TURNIP_TOKEN_FILE=/turnip/run/secrets/token`.

Only the `clone` container SHALL receive `TURNIP_CLONE_SUBMODULES` (see the `checkout` capability). Only the `runner` container SHALL receive `TURNIP_IDLE_TIMEOUT`, the Server's `TURNIP_RUNNER_IDLE_TIMEOUT` as a duration (see the `operation-lifecycle` capability); unset or empty, the Runner SHALL use 30 minutes. Only a copy-out `runner` container SHALL receive `TURNIP_TOOLS_DIR=/turnip/tools`, which the Runner prepends to its own `PATH` at startup.

The Project's merged `runner.env` (see the `configuration` capability) SHALL be set on the `runner` container only, after turnip's own variables, sorted by name, with every `$` doubled so that Kubernetes does not expand `$(VAR)` and the tool receives each value byte for byte.

No container SHALL carry a GitHub credential (see the `runner-security` capability).

#### Scenario: A value containing $(...)
- **WHEN** a Project sets `runner.env` `GREETING: "$(HOME)"`
- **THEN** the tool's process sees `GREETING` with the literal value `$(HOME)`

#### Scenario: runner.env does not reach the clone
- **WHEN** a Project sets `runner.env` `HTTPS_PROXY: http://proxy.example.com`
- **THEN** the variable is present in the `runner` container and absent from the `clone` container

#### Scenario: A Runner started without its environment
- **WHEN** the Runner binary starts with any of `TURNIP_SERVER_ADDR`, `TURNIP_OPERATION_ID`, `TURNIP_PROJECT_NAME`, `TURNIP_PROJECT_DIR`, `TURNIP_TOOL`, `TURNIP_OPERATION`, `TURNIP_REPO_URL`, `TURNIP_COMMIT_SHA` or `TURNIP_TOKEN_FILE` unset or empty
- **THEN** it logs `missing required environment variable(s): ` naming every missing one and exits with status 1 without contacting the Server

#### Scenario: A mutating command's commits
- **WHEN** a mutating command runs the plan made at commit A with base branch commit M1 merged in
- **THEN** both containers receive `TURNIP_COMMIT_SHA` A and `TURNIP_BASE_SHA` M1, whatever the pull request's head and the base branch's tip are
