## MODIFIED Requirements

### Requirement: Closing cleans up
On `closed`, for drafts and forks as for any pull request, the Server SHALL release the pull request's Locks, each with an Operation running under it once that Operation is finalized, and post the list of released Projects (see the `locking` capability for which Locks and the comment's wording), and SHALL delete the pull request's record of plan comments to minimize (see the `pr-comment` capability). Closing SHALL NOT read the configuration: the Locks are found among the repository's Locks (see the `locking` capability), and the record is deleted in any case. Closing SHALL NOT change the `turnip` check.

#### Scenario: A pull request with Locks is closed
- **WHEN** a pull request holding Locks on `web` and `api` is closed without merging
- **THEN** both Locks are released and a comment lists them

#### Scenario: A pull request with no Locks is closed
- **WHEN** a pull request holding no Lock is closed
- **THEN** no comment is posted

#### Scenario: Close with an unreadable configuration
- **WHEN** a pull request is closed and its configuration cannot be fetched
- **THEN** every Lock it holds is still released and listed, and the plan-comment record is deleted

#### Scenario: Closed while an Operation runs
- **WHEN** a pull request is closed while its apply for `web` is running
- **THEN** `web`'s Lock is released once the apply is finalized, and the close comment says so
