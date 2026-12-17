## MODIFIED Requirements

### Requirement: What releases a Lock
A Lock SHALL be released by: a successful mutating command; a plan that succeeds with nothing to apply from `planning` or `plan_stale`; a plan that fails from `planning`; `/turnip unlock` from a writer on the holding pull request while no Operation runs for the Project (targeting, permission and replies are the `commands` and `authorization` capabilities'); and the holding pull request closing or merging (which events trigger it is the `pull-request-lifecycle` capability's). Unlock and close SHALL release from any state. While an Operation runs for the Project, unlock SHALL leave the Lock held (see the `commands` capability), and close SHALL release it when that Operation is finalized, whatever its result, rather than at the close. Releasing a Lock SHALL NOT change the `turnip` check (see the `merge-check` capability).

On close, the Server SHALL find every Lock the pull request holds among the repository's Locks themselves, as unlock does (see the `commands` capability), without reading the configuration, release each, and SHALL post one comment listing them: `Unlocked the following projects since this PR closed:` followed by `- <project>` per line, and a Lock left to be released once its running Operation is finalized as `- <project> (released once its running <operation> finishes)`. No comment SHALL be posted when there is nothing to list. A Lock another pull request holds SHALL be left alone. When the Locks cannot be read, the Server SHALL release none and the comment SHALL read `turnip could not read this pull request's locks, so none were released. Reopen and close the pull request to try again.`

#### Scenario: Apply succeeds
- **WHEN** a mutating command for `web` succeeds
- **THEN** the Lock is released and `web` is free for another pull request

#### Scenario: Merge releases every Lock the configuration names
- **WHEN** a pull request holding Locks on `web` and `api` is merged
- **THEN** both Locks are released and the pull request gets a comment listing `web` and `api`

#### Scenario: Close with an invalid configuration
- **WHEN** a pull request holding a Lock on `web` is closed and its head commit's `turnip.yaml` cannot be parsed
- **THEN** `web`'s Lock is released and the comment lists `web`

#### Scenario: A Project removed by the pull request
- **WHEN** a pull request holding a Lock on `web` removes `web` from `turnip.yaml` and is merged
- **THEN** `web`'s Lock is released and the comment lists `web`

#### Scenario: A close during an apply
- **WHEN** pull request #4 is closed while its apply for `web` is running
- **THEN** `web`'s Lock stays held by #4 until the apply is finalized, so a plan for `web` from #5 meanwhile waits on #4's Lock
- **AND** the close comment lists `web (released once its running apply finishes)`, and the Lock is released when the apply is finalized, whatever its result

#### Scenario: Unlock while a plan runs
- **WHEN** a writer comments `/turnip unlock web` while this pull request's plan for `web` is running
- **THEN** the Lock stays held

#### Scenario: A Project renamed by moving its directory
- **WHEN** a pull request holding a Lock on `web`, a Project named after its directory, moves that directory to `frontend` and is merged
- **THEN** `web`'s Lock is released and the comment lists `web`

#### Scenario: The Locks cannot be read at close
- **WHEN** a pull request holding a Lock on `web` is closed and reading the repository's Locks fails
- **THEN** no Lock is released, and the pull request gets the comment `turnip could not read this pull request's locks, so none were released. Reopen and close the pull request to try again.`
