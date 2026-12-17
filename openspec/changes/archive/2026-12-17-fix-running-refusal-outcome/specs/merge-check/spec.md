## MODIFIED Requirements

### Requirement: Outcomes
Each finished or refused Operation SHALL set its Project's Outcome as follows:

| What happened | Outcome | Summary text |
|---|---|---|
| plan succeeded with something to apply (see the `locking` capability) | awaiting apply | `planned, awaiting apply` |
| plan succeeded with nothing to apply | nothing to apply (done) | `planned, nothing to apply` |
| plan failed, or did not start in time | not planned | `not planned` |
| plan refused because another pull request holds the Lock | not planned | `not planned, locked by PR #<n>` (or `not planned` when the holder is unknown) |
| plan refused because another Operation is running for the Project at another commit (see the `locking` capability) | not planned | `not planned, <operation> running` |
| plan refused for a setting the Server does not permit (see the `runner-access` capability) | refused | `<setting> is not permitted; change turnip.yaml, or permit it in TURNIP_ALLOWED_OVERRIDES` |
| plan refused for turnip's own failure before the Runner Job existed | not planned | `not planned` |
| mutating command succeeded | applied (done) | `applied` |
| mutating command failed, or did not start in time | apply failed | `apply failed` |

A mutating command refused before it ran (no plan, a stale plan, arguments of its own, unmet mutation requirements, an unpermitted setting) SHALL NOT change the record. Releasing a Lock, by `/turnip unlock`, by close or otherwise, SHALL NOT change the record. A plan refused because another Operation is running for the Project at the refused plan's own commit SHALL NOT change the record: that Operation's result sets the Outcome. An Operation runs at the commit its Outcome is recorded on: a plan at the head commit it was started on, a mutating command at its plan's commit. When the running Operation's commit cannot be read, the refusal SHALL be recorded as one at another commit.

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

#### Scenario: A plan commented while another runs on the same commit
- **WHEN** `web` was applied on the head commit, so the `turnip` check passed, and a collaborator comments `/turnip diff web` while a plan for `web` runs on that commit
- **THEN** `web`'s Outcome is unchanged and no `turnip` check run is created or updated for the refusal; the running plan's result sets `web`'s Outcome when it finishes

#### Scenario: A plan commented while an apply of the head's plan runs
- **WHEN** a collaborator comments `/turnip diff web` while the apply of `web`'s plan for the head commit runs
- **THEN** `web`'s Outcome is unchanged until the apply's result sets it to applied or apply failed

#### Scenario: The running plan finishes first
- **WHEN** a plan for `web` is refused because a plan for `web` runs on the same commit, and the running plan's result is recorded before the refusal is handled
- **THEN** `web`'s Outcome is the running plan's, and the `turnip` check reflects it

#### Scenario: The running Operation's commit cannot be read
- **WHEN** a plan for `web` is refused because an apply for `web` is running, and that apply's commit cannot be read
- **THEN** `web`'s Outcome on the refused plan's commit is not planned, shown as `not planned, apply running`
