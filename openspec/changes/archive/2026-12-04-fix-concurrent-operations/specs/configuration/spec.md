## MODIFIED Requirements

### Requirement: Configuration file discovery
turnip SHALL read a repository's configuration from the pull request's head commit, trying `.turnip/config.yaml` first and then `turnip.yaml` at the repository root, and SHALL use the first that exists without merging the two. Only these two paths SHALL be read: no `.yml` spelling and no other directory. A mutating command SHALL use its Project as configured at the commit its plan ran at (see the `locking` capability): every setting it runs with, and every check turnip makes on those settings before it runs, SHALL come from that commit's configuration. Which Projects a command selects SHALL still be decided at the head commit.

#### Scenario: Dedicated directory takes precedence
- **WHEN** a pull request's head commit contains both `.turnip/config.yaml` and `turnip.yaml`
- **THEN** turnip SHALL read `.turnip/config.yaml` only
- **AND** the contents of `turnip.yaml` SHALL have no effect

#### Scenario: Root file used when the directory has none
- **WHEN** the head commit has no `.turnip/config.yaml` but has `turnip.yaml`
- **THEN** turnip SHALL read `turnip.yaml`

#### Scenario: Other spellings are not read
- **WHEN** the head commit has only `turnip.yml` or `.turnip/config.yml`
- **THEN** turnip SHALL treat the repository as having no configuration

#### Scenario: Read at the head commit
- **WHEN** a pull request's head branch changes the configuration
- **THEN** turnip SHALL act on the configuration as written at that head commit, not on the base branch's

#### Scenario: A setting changed after the plan
- **WHEN** Helmfile Project `web` was planned at commit A with `with.environment: staging`, the head commit B changes it to `production`, and `/turnip apply web` is commented
- **THEN** the apply runs with `--environment staging`, as configured at commit A
