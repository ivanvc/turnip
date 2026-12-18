## MODIFIED Requirements

### Requirement: Results report what happened to the Lock
After applying an Operation's result or start timeout to the Lock, the Server SHALL tell the results comment whether this pull request still holds the Project's Lock and, when the transition warrants it, a note saying why it moved (rendering is the `pr-comment` capability's). Both SHALL come from the transition Redis confirmed, never from the transition attempted. The notes SHALL be:

| Transition | Note |
|---|---|
| released after a failed plan | `Lock released: the plan failed, so nothing was recorded. This project is free for another pull request to plan against.` |
| released after a plan with nothing to apply | `Lock released: the plan found nothing to apply. This project is free for another pull request to plan against.` |
| released after a successful mutating command | `Lock released: the operation completed. This project is free for another pull request to plan against.` |
| into `plan_stale` after a failed mutating command | `The stored plan is no longer valid: this operation failed part-way, so infrastructure may have changed since it was planned. Re-plan before retrying. The lock is still held, so no other pull request can act on this project meanwhile.` |
| into `plan_stale` after a mutating command that did not start in time | `The stored plan is no longer valid: no result arrived, and the operation may still be running. Re-plan before retrying. The lock is still held.` |
| a failed plan leaving `plan_stale` | `The plan failed, so the previously stored plan is still unusable. The lock is still held; a successful plan is required before applying.` |
| released because the pull request closed while the Operation ran | ``Lock released: the pull request was closed while this <operation> ran. This project is free for another pull request to plan against.``, with `<operation>` the Operation's name, such as `diff` or `apply` |

A Lock released because a close was waiting on its Operation (see "What releases a Lock") SHALL carry the close's note whatever the Operation reported, in place of any other row's. Every other transition SHALL carry no note. A timed-out Operation SHALL still report its Lock as held when it is.

#### Scenario: A failed apply
- **WHEN** an apply for `web` fails from `plan_ready`
- **THEN** the comment shows `web` as still locked, with the "failed part-way" note

#### Scenario: A plan that found nothing
- **WHEN** a plan for a tool that cannot act without changes reports no changes from `planning`
- **THEN** the comment shows `web` as not locked, with the "found nothing to apply" note

#### Scenario: A plan that did not start in time
- **WHEN** a plan's Runner never reports before the start timeout
- **THEN** the comment still lists the Project as locked by this pull request

#### Scenario: Closed while a plan runs
- **WHEN** a pull request is closed while its `diff` for `web` runs, and the diff then succeeds with changes
- **THEN** the comment shows `web` as not locked, with the note `Lock released: the pull request was closed while this diff ran. This project is free for another pull request to plan against.`

#### Scenario: Closed while an apply fails
- **WHEN** a pull request is closed while its apply for `web` runs, and the apply fails
- **THEN** the comment shows `web` as not locked, with the "closed while this apply ran" note, not the "failed part-way" note
