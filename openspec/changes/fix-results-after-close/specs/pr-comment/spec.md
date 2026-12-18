## MODIFIED Requirements

### Requirement: Section trailer and next steps
After the fenced output, the final piece of a Project's section SHALL carry, in order: for a mutating command its Runner reported, a commit line naming the commit whose plan it ran; a blocked note when another pull request's Lock refused the plan (`Locked by #N.`, which GitHub links to that pull request); the lock note explaining why this Project's Lock moved, when it moved (wording and transitions are the `locking` capability's); and a list of commands for that Project alone. The list SHALL offer `- Apply just this project: `/turnip <apply-op> <name>`` only for a successful plan while this pull request still holds the Project's Lock, whatever the plan's counts and whether they were reported, and never for the result of a mutating operation; `- Re-plan it: `/turnip <plan-op> <name>`` for any result its Runner reported; and `- Release its lock: `/turnip unlock <name>`` only while this pull request still holds the Project's Lock. The apply offered SHALL be the tool's own apply operation (`apply` for Helmfile). A refused Operation offers no command; a timed-out one offers only the unlock while its Lock is held. A section posted while its pull request is closed SHALL offer no command, whatever its result and whether or not the pull request still holds the Project's Lock, since turnip refuses every command on a closed pull request (see the `pull-request-lifecycle` capability).

The commit line SHALL read `Ran the plan made at <sha>.`, or, when that commit was not the pull request's head when the command was given, ``Ran the plan made at <sha>, not the pull request's head (<head sha>). Its result counts toward the `turnip` check of <sha> only.``, each commit written bare as its first seven characters, so GitHub links it.

#### Scenario: Plan with changes keeps its Lock
- **WHEN** `web`'s `diff` succeeds with changes and the pull request holds `web`'s Lock
- **THEN** the section ends with the three lines `Apply just this project: /turnip apply web`, `Re-plan it: /turnip diff web` and `Release its lock: /turnip unlock web`

#### Scenario: Plan blocked by another pull request
- **WHEN** `web`'s plan is refused because pull request #5 holds its Lock
- **THEN** the section's output is `locked by PR #5` and its trailer reads `Locked by #5.`

#### Scenario: A clean plan whose Lock is kept
- **WHEN** `web`'s Helmfile `diff` succeeds with no changes, and the pull request keeps `web`'s Lock because Helmfile acts without changes
- **THEN** the section ends with `Apply just this project: /turnip apply web`, `Re-plan it: /turnip diff web` and `Release its lock: /turnip unlock web`

#### Scenario: A plan whose counts were not reported
- **WHEN** `web`'s Helmfile `diff -q` succeeds, reads `succeeded`, and the pull request keeps `web`'s Lock
- **THEN** the section offers `Apply just this project: /turnip apply web`

#### Scenario: A clean plan whose Lock is released
- **WHEN** a plan for a tool that does not act without changes succeeds with no changes, and its Lock is released
- **THEN** the section offers only `Re-plan it`, with no apply and no unlock

#### Scenario: A successful apply
- **WHEN** `/turnip apply web` succeeds with changes
- **THEN** the section does not offer `Apply just this project`

#### Scenario: A failed plan
- **WHEN** `web`'s `diff` fails
- **THEN** the section does not offer `Apply just this project`

#### Scenario: An apply at the head
- **WHEN** `/turnip apply web` runs the plan made at commit `abc1234`, the pull request's head when the command was given
- **THEN** the section's trailer starts with `Ran the plan made at abc1234.`

#### Scenario: An apply of an earlier commit's plan
- **WHEN** `/turnip apply web` runs the plan made at commit `abc1234` while the pull request's head is `def5678`
- **THEN** the trailer starts with ``Ran the plan made at abc1234, not the pull request's head (def5678). Its result counts toward the `turnip` check of abc1234 only.``

#### Scenario: A result after the pull request closed
- **WHEN** `web`'s `diff` finishes after its pull request was closed
- **THEN** `web`'s section offers no command, not even `Re-plan it`

#### Scenario: A closed pull request still holding a Lock
- **WHEN** `web`'s plan finishes after its pull request was closed, and the pull request still holds `web`'s Lock because the close could not read its Locks
- **THEN** `web`'s section offers neither `Apply just this project` nor `Release its lock`

### Requirement: Footer
The last comment body SHALL end with a footer that speaks for the whole pull request, read when the comment is posted, after every result in it has been applied to its Lock: every Lock the pull request holds, found among the repository's Locks as the unlock command finds them (see the `commands` capability, "Unlock command"), whether or not the comment carries that Project; and the Locks this comment's results released (see the `locking` capability, "Results report what happened to the Lock"). The footer SHALL name Projects in alphabetical order, write `lock` for one Project and `locks` for several, and never print a command carrying arguments. A Lock that changes after the comment is posted SHALL be reported by the comment of the Operation that changed it; the footer already posted SHALL NOT be edited.

On an open pull request, the footer SHALL read:

| The pull request holds | The comment's results released | Footer |
|---|---|---|
| no Lock | none | no footer |
| no Lock | `web`'s Lock | ``This pull request released its lock on `web` and holds no other locks.`` |
| `api`'s Lock | none | ``This pull request holds a lock on `api` until applied or released.`` |
| `api`'s Lock | `web`'s Lock | ``This pull request released its lock on `web`. It still holds a lock on `api` until applied or released.`` |

followed, when the pull request holds a Lock, by `Applying replays the scope each plan recorded, which may be narrower than the whole project.` when any Lock it holds keeps a plan made with arguments, and then `` `/turnip apply` or `/turnip unlock` ``.

On a pull request that is closed when the comment is posted, every results comment SHALL end with a footer, which SHALL offer no command and SHALL NOT carry the replay sentence. It SHALL read `This pull request is closed and holds no locks.` when the pull request holds no Lock. Otherwise it SHALL read `This pull request is closed.`, followed, for the Locks a close is waiting on (see the `locking` capability, "What releases a Lock"), by ``Its lock on `api` is released once its running apply finishes.`` (for several, ``Its locks on `api`, `db` are released once their running operations finish.``), and, for any other Lock it holds, by ``It still holds a lock on `web`. Reopen and close the pull request to release it.`` (for several, ``It still holds locks on `db`, `web`. Reopen and close the pull request to release them.``).

When the pull request's Locks cannot be read, the footer SHALL speak only for the comment's own Projects, from their results, and SHALL claim nothing about any other Lock: it omits `and holds no other locks`, and on a closed pull request reads `This pull request is closed.` followed only by the sentence for the comment's own Projects still held, if any. The failure SHALL be logged and SHALL NOT stop the comment from being posted.

When whether the pull request is closed cannot be read, the comment, its sections included, SHALL be rendered as on an open pull request. The failure SHALL be logged and SHALL NOT stop the comment from being posted.

#### Scenario: Nothing locked
- **WHEN** the pull request holds no Lock and no result in the comment released one
- **THEN** the comment has no footer

#### Scenario: Scoped plan holding a Lock
- **WHEN** `web`'s plan ran with `-l name=api` and holds its Lock
- **THEN** the footer names `web`, carries the replay sentence, and ends with `` `/turnip apply` or `/turnip unlock` ``

#### Scenario: A Lock on a Project the comment does not carry
- **WHEN** the pull request holds Locks on `web` and `api`, and a `/turnip diff web` comment carries only `web`
- **THEN** the footer reads ``This pull request holds locks on `api`, `web` until applied or released.`` and ends with `` `/turnip apply` or `/turnip unlock` ``

#### Scenario: An apply releasing one of two Locks
- **WHEN** the pull request holds Locks on `web` and `api`, and `/turnip apply web` succeeds
- **THEN** the footer reads ``This pull request released its lock on `web`. It still holds a lock on `api` until applied or released.``, then `` `/turnip apply` or `/turnip unlock` ``

#### Scenario: The last Lock released
- **WHEN** `/turnip apply web` succeeds and the pull request holds no other Lock
- **THEN** the footer reads ``This pull request released its lock on `web` and holds no other locks.``, with no command

#### Scenario: Closed while a plan runs
- **WHEN** a pull request is closed while its `diff` for `web` runs, and the diff then finishes
- **THEN** its results comment ends with `This pull request is closed and holds no locks.`, with no command

#### Scenario: Closed while two Operations run
- **WHEN** a pull request is closed while its `diff` for `web` and, from another trigger, its apply for `api` run, and the diff finishes first
- **THEN** the diff's results comment ends with ``This pull request is closed. Its lock on `api` is released once its running apply finishes.``
- **AND** when the apply finishes, its results comment ends with `This pull request is closed and holds no locks.`

#### Scenario: A Lock the close did not release
- **WHEN** a pull request is closed while its `diff` for `web` runs, the close cannot read its Locks, and the diff then succeeds, keeping `web`'s Lock
- **THEN** its results comment ends with ``This pull request is closed. It still holds a lock on `web`. Reopen and close the pull request to release it.``, with no command

#### Scenario: The Locks cannot be read for the footer
- **WHEN** `/turnip apply web` succeeds on an open pull request and reading the repository's Locks fails
- **THEN** the footer reads ``This pull request released its lock on `web`.``, saying nothing about any other Lock, and the comment is still posted

#### Scenario: Whether the pull request is closed cannot be read
- **WHEN** `web`'s `diff` finishes with changes and reading the pull request's state fails
- **THEN** `web`'s section offers its commands and the footer reads as on an open pull request, and the comment is still posted
