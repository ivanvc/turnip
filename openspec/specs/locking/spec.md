# locking Specification

## Purpose
A per-Project Lock, kept in Redis or Valkey, stops two pull requests from acting on the same Project at once and carries a plan's record to the mutating command that replays it. End users rely on it to apply exactly what was reviewed; operators rely on it to keep infrastructure from being changed underneath a pending plan.

## Requirements

### Requirement: One Lock per Project, held by one pull request, with no expiry
The Server SHALL keep at most one Lock per Project, stored in the Redis or Valkey instance it is configured with under the key `lock:<owner>/<repo>/<project name>`. A Lock SHALL record the holding pull request's number, when it was taken, who took it (the commenter's login, or `auto` for an automatic plan), its state, the Operation running under it, if any (see "The running Operation"), and the plan record (see "The plan record"). A Lock SHALL have no time to live: it SHALL be released only by the events in "What releases a Lock", never by a timer. Every Server replica SHALL read and write the same Locks, so a Lock taken through one replica is honored by all of them.

#### Scenario: A first plan takes the Lock
- **WHEN** a plan is dispatched for Project `web` and no Lock exists for it
- **THEN** the Server creates the Lock held by that pull request, in state `planning`

#### Scenario: An abandoned pull request keeps its Lock
- **WHEN** a pull request holding a Lock receives no further events for weeks
- **THEN** the Lock is still held, and only a release event or `/turnip unlock` frees it

#### Scenario: A Lock taken on one replica is honored by another
- **WHEN** one Server replica takes the Lock for `web` and another replica handles a different pull request's plan for `web`
- **THEN** the second replica refuses that plan as waiting on the Lock

### Requirement: Acquiring a Lock for a plan is atomic
Every plan, automatic or comment-triggered, SHALL acquire its Project's Lock before anything runs. Creating a Lock SHALL succeed only when none exists, so that when several replicas race for the same Project exactly one pull request ends up holding it. A plan from the pull request that already holds the Lock SHALL proceed, unless an Operation is running for the Project (see "One Operation per Project at a time"), and apply the plan-dispatched transition in the same step (see "Lock states and transitions"). Every state change SHALL be a compare-and-set on both the holding pull request and the current state; a change that loses a race SHALL be retried against the new state, up to five attempts.

When another pull request holds the Lock, the plan SHALL be refused as a lock wait: nothing runs, the Project's row in the results comment reads `locked by PR #<n>` and its trailer names the pull request as `#<n>`, which GitHub links (see the `pr-comment` capability), the Project's check is queued (see the `project-checks` capability), and the `turnip` check records the Project as not planned (see the `merge-check` capability). When the holder cannot be read, the row SHALL read `locked by another PR` without naming a number. The Server SHALL NOT re-plan on its own when the Lock is later released.

When the Lock cannot be acquired because Redis fails or the state keeps moving through every attempt, the plan SHALL be refused as turnip's own failure, with the reason `acquiring lock: <error>` in the comment and the Project's check failed with the title `lock could not be acquired`.

#### Scenario: Two pull requests race for one Project
- **WHEN** pull requests #4 and #5 dispatch a plan for `web` at the same moment through different replicas, and no Lock exists
- **THEN** exactly one of them holds the Lock and runs its plan
- **AND** the other is refused as a lock wait naming the holder

#### Scenario: The holder re-plans
- **WHEN** pull request #4 holds the Lock for `web`, nothing is running for it, and #4 dispatches another plan for it
- **THEN** the plan runs under the same Lock

#### Scenario: Another pull request holds the Lock
- **WHEN** pull request #5 plans `web` while #4 holds its Lock
- **THEN** no Runner Job is created for `web`
- **AND** the comment's row for `web` reads `locked by PR #4`, and its trailer names `#4`, which GitHub links to pull request #4

#### Scenario: Redis is unreachable
- **WHEN** a plan is dispatched and the Lock cannot be read or written
- **THEN** the plan is refused with `acquiring lock: <error>`
- **AND** the Project's check fails with the title `lock could not be acquired`

### Requirement: Lock states and transitions
A held Lock SHALL be in one of three states: `planning` (held, no successful plan recorded), `plan_ready` (a recorded plan describes the change at the current head and may be applied) or `plan_stale` (a plan was recorded and has since been invalidated; the Lock is held but cannot be applied). An absent Lock has no state. A stored state the Server does not recognize, including a Lock written with no state at all, SHALL be treated as `plan_stale`.

Each finished or dispatched Operation SHALL move the Lock according to this table, where "released" deletes the Lock and "unchanged" leaves it as it was:

| Event | from `planning` | from `plan_ready` | from `plan_stale` |
|---|---|---|---|
| plan dispatched | `planning` | `plan_stale` | `plan_stale` |
| plan succeeded with something to apply | `plan_ready` | unchanged | `plan_ready` |
| plan succeeded with nothing to apply | released | unchanged | released |
| plan failed | released | unchanged | `plan_stale` |
| plan did not start in time | `planning` | unchanged | `plan_stale` |
| mutating command succeeded | released | released | released |
| mutating command failed | `plan_stale` | `plan_stale` | `plan_stale` |
| mutating command did not start in time | `plan_stale` | `plan_stale` | `plan_stale` |
| `/turnip unlock` | released | released | released |
| pull request closed | released | released | released |

A plan has something to apply when it reported any addition, change or destruction, or when its tool can act without changes (see the `plugins` capability). An Operation whose tool is not registered SHALL be treated as a mutating command. A start timeout is the operation-lifecycle sweep's (see the `operation-lifecycle` capability).

#### Scenario: A successful plan with changes
- **WHEN** a plan for `web` in state `planning` succeeds and reports one change
- **THEN** the Lock moves to `plan_ready` and records the plan

#### Scenario: A first plan fails
- **WHEN** the first plan for `web` fails
- **THEN** the Lock is released, since nothing had been recorded

#### Scenario: A re-plan fails after an earlier plan succeeded
- **WHEN** a plan for `web` fails while its Lock is `plan_stale`
- **THEN** the Lock stays held in `plan_stale`

#### Scenario: A clean plan for a tool that acts without changes
- **WHEN** a Helmfile plan in state `planning` succeeds with no changes
- **THEN** the Lock moves to `plan_ready`, since `sync` can still act

#### Scenario: An apply fails part-way
- **WHEN** a mutating command for `web` fails while its Lock is `plan_ready`
- **THEN** the Lock stays held and moves to `plan_stale`

#### Scenario: An unrecognized stored state
- **WHEN** a Lock's stored state is empty or a value the Server does not know
- **THEN** it is treated as `plan_stale`: a mutating command is refused and a failed plan does not release it

### Requirement: A new plan supersedes the stored plan when it is dispatched
Dispatching a plan for a Project whose Lock is `plan_ready` SHALL move it to `plan_stale` at once, before the Runner reports, so that no mutating command can be admitted against the previous plan while the new one runs. The supersession itself SHALL NOT be announced; the new plan's own result says what it found, and a failing re-plan announces that the stored plan is still unusable. A push by itself SHALL supersede no stored plan: a Project the push does not plan keeps its plan, appliable at the commit it was made at (see "Admitting a mutating command").

#### Scenario: A push re-plans a matched Project
- **WHEN** `web` has a `plan_ready` Lock and a push changes a file its `whenModified` matches
- **THEN** the automatic plan's dispatch moves the Lock to `plan_stale`
- **AND** an apply arriving before the new plan finishes is refused as already running (see "One Operation per Project at a time")

#### Scenario: A push leaves a Project planned by name ready
- **WHEN** `api` was planned by name and holds a `plan_ready` Lock, and a push changes no file its `whenModified` matches
- **THEN** the Lock stays `plan_ready`, and an apply runs the plan recorded on the earlier commit, at that commit

### Requirement: The plan record
When a plan succeeds with something to apply, the Lock SHALL record, alongside the move to `plan_ready`: the commit the plan ran at and the base branch commit merged into it (none when no base branch was given), the arguments the plan ran with (as the Runner received them), the plan artifact the Runner returned (which may be empty, as for Helmfile), the plan's add, change and destroy counts, whether those counts were reported (see the `plugins` capability), and the sha256 digest of the image the plan's Pod ran. The digest SHALL be read from the plan's Pod when the result arrives; when it cannot be read it SHALL be recorded as empty and the plan still succeeds. No other event SHALL write the plan record. What a mutating command does with the recorded digest is the `tool-images` capability's.

#### Scenario: A scoped plan is recorded
- **WHEN** `/helmfile diff web -- -l name=api` succeeds with changes
- **THEN** the Lock records the commit the plan ran at, the base branch commit merged into it, the arguments `-l name=api`, the counts and the image digest

#### Scenario: The digest cannot be read
- **WHEN** a plan succeeds but its Pod is gone before the digest is read
- **THEN** the Lock moves to `plan_ready` with an empty digest

#### Scenario: A plan whose counts were not reported
- **WHEN** `/helmfile diff web -- -q` succeeds, so its counts are not reported, and `/helmfile apply web` then replays it
- **THEN** the Lock records that the counts were not reported, and the apply's running check is titled `running the recorded plan, succeeded, -q`, never `no changes`

### Requirement: Admitting a mutating command
A mutating command (any Operation other than the tool's plan) SHALL run only when the requesting pull request holds the Project's Lock in state `plan_ready` with a non-empty recorded image digest, and no Operation is running for the Project. It SHALL then run against the recorded commit with the recorded base branch commit merged in, whatever the pull request's head and the base branch's tip are by then, with the recorded arguments and plan artifact, and its check SHALL show the recorded counts while it runs (see the `project-checks` capability). Otherwise it SHALL be refused before any Runner Job or check is created, leaving the Lock and the `turnip` check unchanged, with the reason of the first of these conditions that holds in the Project's row of the results comment:

| Condition | Reason |
|---|---|
| no Lock, or another pull request's Lock | `no lock (or a different PR's lock) is held; a new plan is required` |
| an Operation running for the Project | `` `<operation>` is already running for this project; try again once it finishes `` |
| Lock in `plan_stale` | `the recorded plan is no longer valid: a new commit, a failed plan, or an operation that did not complete has superseded it. Re-plan before retrying.` |
| Lock in `planning` | `no plan recorded; a new plan is required` |
| recorded digest empty | `the image this plan ran could not be recorded; re-plan` |
| the configuration at the plan's commit cannot be read, or no longer declares the Project | `reading the configuration at <sha>: <error>` |
| the Lock cannot be read | `reading lock: <error>` or `retrieving plan: <error>` |

Refusals for arguments on a mutating command, unmet mutation requirements or a refused override leave no trace on the Lock; they belong to the `commands`, `authorization` and `runner-access` capabilities.

#### Scenario: Apply after a successful plan
- **WHEN** `/turnip apply web` is commented and this pull request holds `web`'s Lock in `plan_ready` with a recorded digest
- **THEN** the apply runs with the arguments and artifact the plan recorded

#### Scenario: Apply after a push superseded the plan
- **WHEN** `/turnip apply web` is commented while `web`'s Lock is `plan_stale`
- **THEN** no Runner Job is created and the row reads the "no longer valid" reason

#### Scenario: Apply on a Project another pull request holds
- **WHEN** `/turnip apply web` is commented on #5 while #4 holds `web`'s Lock
- **THEN** the apply is refused with `no lock (or a different PR's lock) is held; a new plan is required`

#### Scenario: Two applies in quick succession
- **WHEN** two `/turnip apply web` comments arrive while the Lock is `plan_ready`
- **THEN** the first is admitted, and the second is refused as already running (see "One Operation per Project at a time")

#### Scenario: Apply after the head moved
- **WHEN** `web`'s plan was recorded at commit A, a push has since made commit B the head, and `/turnip apply web` is commented
- **THEN** the apply runs against commit A with the base branch commit its plan merged, using commit A's configuration, and its check and Outcome are on commit A (see the `checkout`, `configuration`, `project-checks` and `merge-check` capabilities)

#### Scenario: Apply after the base branch moved
- **WHEN** `web`'s plan merged base branch commit M1, the base branch has since moved to commit M2, and `/turnip apply web` is commented
- **THEN** the apply runs with M1 merged in, not M2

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

### Requirement: Results for a Lock that has moved on
A result or timeout for a Project whose Lock no longer exists SHALL change nothing and SHALL still be reported, with the Project shown as not locked. A combination the transition table leaves unchanged SHALL change nothing. A result for a Lock now held by a different pull request SHALL change nothing and be logged as an error.

#### Scenario: Closed while an apply runs
- **WHEN** a pull request is closed while its apply for `web` is running, and the apply then succeeds
- **THEN** the result is still posted, showing `web` as not locked

#### Scenario: A result for another pull request's Lock
- **WHEN** a result arrives for `web` after #4's Lock was unlocked and #5 has since taken it
- **THEN** #5's Lock is unchanged

### Requirement: One Operation per Project at a time
While an Operation runs for a Project, any other Operation for that Project, plan or mutating, automatic or commented, SHALL be refused before its own check or Runner Job is created, with the reason `` `<operation>` is already running for this project; try again once it finishes ``, naming the running Operation. turnip SHALL NOT queue the refused Operation or run it later. A plan from another pull request SHALL still be refused as a lock wait (see "Acquiring a Lock for a plan is atomic").

#### Scenario: A plan commented while the automatic plan runs
- **WHEN** a collaborator comments `/turnip diff web` while the automatic plan for `web` is running
- **THEN** no Runner Job is created for the comment's plan, and its row reads `` `diff` is already running for this project; try again once it finishes ``

#### Scenario: A push during an apply
- **WHEN** a push changes a file `web` matches while this pull request's apply for `web` is running
- **THEN** the automatic plan for `web` is refused with `` `apply` is already running for this project; try again once it finishes ``
- **AND** the new commit's `turnip` check counts `web` as not planned until it is planned

#### Scenario: A second apply while the first runs
- **WHEN** a writer comments `/turnip apply web` while an apply for `web` from this pull request is running
- **THEN** the second apply is refused with `` `apply` is already running for this project; try again once it finishes ``, and only the first runs

#### Scenario: Other Projects proceed
- **WHEN** a collaborator comments `/turnip diff *` while this pull request's apply for `web` is running
- **THEN** `web` is refused, and every other Project is planned

### Requirement: The running Operation
The Lock SHALL record the Operation running under it, written in the same compare-and-set that admits the Operation (acquiring the Lock for a plan, or admitting a mutating command), so of two commands racing for one Project exactly one is admitted. Only that Operation SHALL clear it: when its result is applied to the Lock, when the sweep finalizes or abandons it (see the `operation-lifecycle` capability), or when it is refused after being admitted. An Operation SHALL count as running only while its Operation Record exists.

#### Scenario: Two applies through two replicas
- **WHEN** two `/turnip apply web` comments are handled at the same moment by two Server replicas, and `web`'s Lock is `plan_ready`
- **THEN** exactly one apply is admitted, and the other is refused as already running

#### Scenario: The running Operation reports
- **WHEN** the plan running for `web` reports its result
- **THEN** `web` has no running Operation, and the next command for it is admitted

#### Scenario: A Runner Job Kubernetes refuses
- **WHEN** a plan for `web` is admitted and Kubernetes then refuses its Runner Job
- **THEN** `web` has no running Operation

#### Scenario: An Operation Record that expired
- **WHEN** `web`'s Lock names a running Operation whose Operation Record has expired without being finalized
- **THEN** that Operation no longer counts as running, and a new command for `web` is admitted
