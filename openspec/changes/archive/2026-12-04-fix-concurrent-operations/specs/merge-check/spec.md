## MODIFIED Requirements

### Requirement: A record per pull request and head commit
The Server SHALL keep, in Redis or Valkey, one record per pull request and head commit holding each Project's latest Outcome on that commit. A Project SHALL enter the record when any plan or mutating command finishes, or a plan is refused, for it on that commit, whether triggered automatically or by comment and whether or not the pull request's changes match it. Writing one Project's Outcome SHALL replace that Project's previous Outcome and leave every other Project's alone. An Outcome SHALL be written to the record of the commit the Operation ran against (for a mutating command, the commit its plan ran at; see the `locking` capability), so a result arriving after a push lands on the earlier commit's record, and an apply of an earlier commit's plan never counts toward the head's verdict. A new head commit SHALL start with an empty record. A record SHALL expire 90 days after its last write and SHALL NOT be deleted when the pull request closes.

#### Scenario: Applying one of two planned Projects
- **WHEN** `web` and `api` were planned on a commit and `/turnip apply web` succeeds
- **THEN** the record shows `web` applied and `api` still awaiting apply

#### Scenario: A Project planned by name
- **WHEN** `/turnip diff api` plans a Project the pull request's changes do not match
- **THEN** `api` enters the record and counts toward the verdict

#### Scenario: A push
- **WHEN** a new commit is pushed
- **THEN** the `turnip` check on the new commit starts from an empty record

#### Scenario: A result arrives after a push
- **WHEN** a plan dispatched on commit A finishes after commit B was pushed
- **THEN** its Outcome is written to commit A's record, not commit B's

#### Scenario: An apply of an earlier commit's plan
- **WHEN** `web`'s plan was made at commit A, commit B is now the head, and `/turnip apply web` succeeds
- **THEN** `web` is applied in commit A's record, and commit B's record and `turnip` check are unchanged

### Requirement: Outcomes
Each finished or refused Operation SHALL set its Project's Outcome as follows:

| What happened | Outcome | Summary text |
|---|---|---|
| plan succeeded with something to apply (see the `locking` capability) | awaiting apply | `planned, awaiting apply` |
| plan succeeded with nothing to apply | nothing to apply (done) | `planned, nothing to apply` |
| plan failed, or did not start in time | not planned | `not planned` |
| plan refused because another pull request holds the Lock | not planned | `not planned, locked by PR #<n>` (or `not planned` when the holder is unknown) |
| plan refused because another Operation is running for the Project (see the `locking` capability) | not planned | `not planned, <operation> running` |
| plan refused for a setting the Server does not permit (see the `runner-access` capability) | refused | `<setting> is not permitted; change turnip.yaml, or permit it in TURNIP_ALLOWED_OVERRIDES` |
| plan refused for turnip's own failure before the Runner Job existed | not planned | `not planned` |
| mutating command succeeded | applied (done) | `applied` |
| mutating command failed, or did not start in time | apply failed | `apply failed` |

A mutating command refused before it ran (no plan, a stale plan, arguments of its own, unmet mutation requirements, an unpermitted setting) SHALL NOT change the record. Releasing a Lock, by `/turnip unlock`, by close or otherwise, SHALL NOT change the record.

#### Scenario: A plan blocked by another pull request's Lock
- **WHEN** the plan for `web` is refused because pull request #5 holds its Lock
- **THEN** `web`'s Outcome is not planned, shown as `not planned, locked by PR #5`

#### Scenario: A refused apply
- **WHEN** `/turnip apply web` is refused because the stored plan is no longer valid
- **THEN** `web`'s Outcome is unchanged

#### Scenario: Unlock does not satisfy the check
- **WHEN** `web` is awaiting apply and a writer comments `/turnip unlock web`
- **THEN** `web` is still awaiting apply and the check does not pass

#### Scenario: A plan refused while an Operation runs
- **WHEN** the automatic plan for `web` is refused because this pull request's apply for `web` is running
- **THEN** `web`'s Outcome on the new commit is not planned, shown as `not planned, apply running`
