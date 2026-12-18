# Design

## Context

A results comment is built once per trigger, when its last Project
completes: `finishOperation` completes the Project in its trigger, and
the replica completing the last one calls `postResults`, which splits
the results into a plan comment and an apply comment and renders each
with `github.BuildConsolidatedComment`. The footer today is built from
the comment's own results alone (`ProjectResult.Locked`), so it knows
nothing about the pull request's other Locks, and nothing renders
differently on a closed pull request.

What the comment needs is already stored, just not read at that point:

| Fact | Where it is today |
|---|---|
| The pull request is closed | `GetPullRequest`'s `Open`, which the comment path already reads to refuse commands on a closed pull request |
| Every Lock the pull request holds | the repository's Locks, through `listHeldLocks`, shared by close and bare `/turnip unlock` (`fix-lock-release-on-close`) |
| A close is waiting on a Lock's running Operation | `LockData.ReleasePending`, exposed on `Snapshot` but not on `LockStatus`, which the listing returns |
| A held Lock's plan was scoped | `LockData.PlanArgs`, likewise not on `LockStatus` |
| A release was the close's | nowhere: `locks.Apply` and `EndOperation` return `Transition{Released: true}` for it, the same as any release, so `lockNoteFor` falls through to its generic `Lock released.` |

The close's release reaches a results comment from the result
(`HandleResult`) and from the start timeout (`sweep.go`), both through
`locks.Apply`. An abandoned Operation and one refused after its
admission end through `EndOperation`, which releases the Lock too when
a close is waiting.

## Goals / Non-Goals

**Goals:**

- Every results comment's footer speaks for the whole pull request: the
  Locks it holds and the ones the comment released, read just before
  posting.
- A results comment on a closed pull request offers no command, and its
  footer says whether the pull request still holds a Lock.
- A Lock released because a close was waiting on its Operation carries
  the close's note, whatever the Operation reported.

**Non-Goals:**

- Editing a footer already posted when a Lock changes later.
- A lock note for an abandoned Operation or one refused after its
  admission: the `locking` requirement covers a result or a start
  timeout, and these never carried a note. The footer reports their
  release (Decision 5).
- Any change to the close comment, or to whether results are posted on a
  closed pull request.

## Decisions

```mermaid
sequenceDiagram
    participant GH as GitHub
    participant S as Server
    participant L as Lock manager
    participant R as Runner
    Note over S,L: web's diff is running
    GH->>S: pull_request closed
    S->>L: ReleaseOnClose(web)
    L-->>S: kept, release pending (diff running)
    S->>GH: close comment: web (released once its running diff finishes)
    R->>S: diff result
    S->>L: Apply(result)
    L-->>S: Transition{Released, ByClose}
    Note over S: section note: closed while this diff ran
    S->>S: last Project of the trigger: postResults
    S->>GH: GetPullRequest: Open = false
    S->>L: listHeldLocks: none
    S->>GH: results comment, no commands, footer: closed and holds no locks
```

### 1. Whether the pull request is closed comes from GitHub, read in `postResults`

`postResults` calls `GetPullRequest` once per trigger, before rendering
either comment, and passes `!Open` to the renderer as `Closed`. When the
read fails, the comment is rendered as on an open pull request, and the
failure is logged.

- **Alternative considered:** infer it from the Locks: a release by the
  close (Decision 3), or a listed Lock a close is waiting on.
  **Rejected because:** a closed pull request whose close could not read
  its Locks, or whose result found no Lock left, shows neither, so its
  comment would still offer the commands turnip refuses, which is half
  of the defect being fixed.
- **Alternative considered:** a "closed" marker in Redis, written by the
  close handler. **Rejected because:** it is a second record of a fact
  GitHub owns. A reopen must clear it, and a failed write leaves it
  wrong in either direction.
- **Alternative considered:** rendering as closed when the read fails.
  **Rejected because:** a false "This pull request is closed" is worse
  than a command that turns out to be refused, which is today's
  behavior.

The spec delta's "Footer" requirement gains the fallback: when whether
the pull request is closed cannot be read, the comment, its sections
included, is rendered as on an open pull request.

### 2. The footer reads the Locks through `listHeldLocks`, once per trigger

`postResults` lists the pull request's Locks right after reading its
state, after every result in the trigger has been applied to its Lock,
and both comments render from that one listing. A listing that fails
leaves the footer speaking for the comment's own Projects, from their
results, as the spec says. The renderer receives:

```go
func BuildConsolidatedComment(results []ProjectResult, pr PullRequestLocks, maxPartsPerProject int, notices ...string) []string
```

| `PullRequestLocks` field | Meaning |
|---|---|
| `Closed bool` | the pull request is closed when the comment is posted: no section or footer offers a command, and the footer uses the closed sentences |
| `Known bool` | the repository's Locks were read; when false, the footer speaks only for the comment's own Projects and claims nothing about others |
| `Held []HeldLock` | every Lock the pull request holds, in Project name order |

| `HeldLock` field | Meaning |
|---|---|
| `Project string` | the Project's name |
| `Scoped bool` | its stored plan was made with arguments, which brings the replay sentence on an open pull request |
| `ReleasedAfter string` | the running Operation a close is waiting on, such as `apply`; empty when no close is waiting |

`ProjectResult` gains `LockReleased bool`: this result's transition, as
Redis confirmed it, released the Project's Lock. The footer's "released"
sentence names those results.

- **Alternative considered:** list the Locks in each `HandleResult`,
  where the result's own transition is applied. **Rejected because:**
  the comment is posted only when the trigger's last Project completes,
  so an earlier listing could miss Locks the trigger's later results
  released.
- **Alternative considered:** the footer infers "released" from
  `!Locked` with a lock note. **Rejected because:** a result whose Lock
  was already gone (the close released it before the result arrived)
  is also `!Locked`, and this result released nothing. It would also tie
  the footer to which transitions carry notes.

### 3. The lock manager reports a release by the close

`Transition` gains `ByClose bool`, set by `Apply` and `EndOperation`
when they release because a close was waiting (`ReleasePending`).
`lockNoteFor` returns the close's note, naming the Operation, whenever
`ByClose` is set, ahead of the event's own row; its generic
`Lock released.` fallback goes, since no other release reaches it.

- **Alternative considered:** the orchestrator infers the close from the
  event, as a release the event alone would not cause. **Rejected
  because:** a failed plan or a successful apply releases on its own
  too, so under a close the event cannot tell which note applies, and
  the spec gives the close's note precedence.
- **Alternative considered:** read a `Snapshot` before applying the
  result. **Rejected because:** the notes come from the transition Redis
  confirmed (`locking`), and a close landing between that read and the
  apply would be missed.

### 4. `LockStatus` carries `ReleasePending` and `PlanArgs`

`statusOf` copies both from `LockData`, so `ListLocks`, and with it
`listHeldLocks`, answer the footer in one listing. `ReleasePending` is
reported only while the Operation is live: a read that finds a pending
release with no live Operation already deletes the Lock, so it is not
listed.

- **Alternative considered:** a `Snapshot` read per held Lock.
  **Rejected because:** it is one more Redis read per Lock for data the
  listing has already decoded.

### 5. Abandonment and a refusal after admission keep no note

Both end through `EndOperation` and can release a Lock a close was
waiting on. Their sections stay as they are; the closed footer, read
from the listing afterward, reports that the pull request no longer
holds the Lock.

- **Alternative considered:** give them the close's note too.
  **Rejected because:** `locking` scopes the notes to a result or a
  start timeout, these sections never carried a lock note, and on an
  open pull request these paths release nothing (only a close sets a
  pending release). The footer already answers the reader's question.

## Documentation

- **`docs/using/pull-requests.md`, "Closed and merged pull requests":**
  an operation that finishes after the close still posts its results.
  They offer no command, and the comment ends by saying whether the pull
  request still holds a lock, and how to release one the close could
  not.
- **The same page, on why a lock stays held:** the footer lists every
  lock the pull request holds, from any comment, not just the projects
  in this one, and the locks this comment released.
- **The same page, on the commands a comment offers:** the comment
  closes by naming every project this pull request holds a lock on, and
  the ones it released; on a closed pull request it offers no command.

## Verification

- **`internal/lock`:** `Apply` and `EndOperation` return `ByClose` when
  a close was waiting, and not otherwise. `GetLockStatus` and
  `ListLocks` report `ReleasePending` while the Operation runs, and
  `PlanArgs`.
- **`internal/github`:** comment tests for each row of the spec's
  tables:
  - the four open-pull-request footers, singular and plural, names in
    alphabetical order, the replay sentence from `Scoped`, and commands
    only while a Lock is held;
  - the closed footers: none held, one and several released after a
    running Operation, one and several still held, and both at once;
  - `Known` false, open and closed;
  - a closed pull request's sections offer no command, even with
    `Locked` set.
- **`internal/orchestrator`:**
  - the close's note after a successful plan, a failed apply and a
    start timeout;
  - `postResults` reads the pull request's state and its Locks once per
    trigger;
  - one test per spec scenario: another Project's Lock, an apply
    releasing one of two, the last Lock released, a Lock the close did
    not release, the Locks unreadable, and the state unreadable.
- **The checkpoint that matters:** the pilot's sequence end to end, on
  the real lock manager. A diff for `web` is admitted, the pull request
  closes through the close handler (its comment lists `web (released
  once its running diff finishes)`), and the diff's result then arrives.
  The results comment's section carries the close's note and no command,
  and the comment ends with `This pull request is closed and holds no
  locks.` A second variant closes while `api`'s apply also runs: the
  diff's comment names `api` as released once its apply finishes, and
  the apply's comment says the pull request holds no locks.
- **`make docs-check`** for the pages above.
- **The pilot:** merge a pull request while its diff runs. Its results
  comment ends with `This pull request is closed and holds no locks.`
  and offers no command.

## Risks / Trade-offs

- **Two more reads per results comment:** `GetPullRequest`, and a
  listing of the repository's Locks (the scan bare `/turnip unlock`
  runs). Both are per trigger, not per Project.
- **The footer is a snapshot.** Another of the pull request's
  Operations finishing moments later changes the answer, and that
  Operation's own comment then shows the new state; the spec says so.
- **A close landing between the state read and the post** renders the
  comment as open, offering commands turnip will refuse; the close
  comment follows it. The window is the time it takes to post.
- **A footer naming many Locks** is longer, and the packing already
  reserves the footer's length in the last body.

## Migration Plan

None. The stored Lock value does not change: `ReleasePending` and
`PlanArgs` are already written, and only read in one more place.
