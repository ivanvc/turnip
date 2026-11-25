## MODIFIED Requirements

### Requirement: A push re-plans and supersedes matched plans
A `synchronize` event SHALL run the automatic plan against the new head commit. Each matched Project's plan dispatch SHALL supersede that Project's stored plan (see the `locking` capability), and the `turnip` check SHALL start afresh on the new commit (see the `merge-check` capability). Projects the push does not match SHALL NOT be planned, and their stored plans SHALL stay appliable at the commit they were made at (see the `locking` capability).

#### Scenario: A push touches a planned Project
- **WHEN** `web` holds a `plan_ready` Lock and a push changes a file `web` matches
- **THEN** `web`'s stored plan stops being appliable as soon as the new plan is dispatched

#### Scenario: A push leaves an unmatched Project's plan in place
- **WHEN** `api` was planned with `/turnip diff api` and a later push changes no file `api` matches
- **THEN** `api`'s Lock stays `plan_ready`, and `/turnip apply api` runs the earlier commit's plan at that commit

### Requirement: Drafts are not planned automatically
For `opened`, `synchronize` and `reopened` on a draft pull request, the Server SHALL do nothing: no configuration fetch, no Lock, no Runner Job, no check, no comment. `ready_for_review` SHALL plan the pull request exactly as though it had just been opened. Comment triggers SHALL work on a draft as on any other pull request, and close handling SHALL run for a draft. This SHALL NOT be configurable.

#### Scenario: A draft is opened
- **WHEN** a draft pull request is opened
- **THEN** turnip does nothing

#### Scenario: A draft is marked ready
- **WHEN** a draft pull request is marked ready for review
- **THEN** the automatic plan runs, with no extra push needed

#### Scenario: A plan requested on a draft
- **WHEN** a collaborator comments `/turnip diff` on a draft
- **THEN** the plan runs, taking Locks as on any pull request

#### Scenario: A draft holding a plan is pushed to
- **WHEN** a draft whose `web` Lock is `plan_ready` receives a push
- **THEN** the Lock stays `plan_ready`, and an apply runs that plan at the commit it was made at

### Requirement: Closing cleans up
On `closed`, for drafts and forks as for any pull request, the Server SHALL release the pull request's Locks, each with an Operation running under it once that Operation is finalized, and post the list of released Projects (see the `locking` capability for which Locks and the comment's wording), and SHALL delete the pull request's record of plan comments to minimize (see the `pr-comment` capability). The record SHALL be deleted even when the configuration cannot be read. Closing SHALL NOT change the `turnip` check.

Known issue: close finds the Locks to release from the head commit's configuration, so renamed or removed Projects keep their Locks and an unreadable configuration releases nothing (only logged). Fix proposed in change `fix-lock-release-on-close`.

#### Scenario: A pull request with Locks is closed
- **WHEN** a pull request holding Locks on `web` and `api` is closed without merging
- **THEN** both Locks are released and a comment lists them

#### Scenario: A pull request with no Locks is closed
- **WHEN** a pull request holding no Lock is closed
- **THEN** no comment is posted

#### Scenario: Close with an unreadable configuration
- **WHEN** a pull request is closed and its configuration cannot be fetched
- **THEN** no Lock is released, the failure is logged, and the plan-comment record is still deleted

#### Scenario: Closed while an Operation runs
- **WHEN** a pull request is closed while its apply for `web` is running
- **THEN** `web`'s Lock is released once the apply is finalized, and the close comment says so
