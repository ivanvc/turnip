# Design

## Context

See `proposal.md` for why. The code today:

- **Close** (`handlePRClosed`, `internal/orchestrator/pullrequest.go`)
  fetches `turnip.yaml` at the head commit and calls `ReleaseOnClose`
  for each configured Project's key. A fetch or parse failure is logged
  and releases nothing. A release error other than
  `ErrLockedByOtherPR` is logged, and its Project is left out of the
  comment.
- **Bare `/turnip unlock`** (`handleUnlock`,
  `internal/orchestrator/comment.go`) already finds a pull request's
  Locks without the configuration. It lists the repository's Locks with
  `ListLocks` under the prefix `<owner>/<repo>/`, keeps those this pull
  request holds, and sorts them by Project name. `ListLocks` reads every
  matching Lock before it returns and fails as a whole when any read
  fails.
- **`ReleaseOnClose`** (`internal/lock`) releases from any state. It
  leaves the release pending under a running Operation, and returns
  `ErrLockedByOtherPR` when the Lock has changed hands. It does not
  change.
- **A Lock's key** is `<owner>/<repo>/<project>`. The prefix's trailing
  slash keeps `owner/repo` from matching `owner/repo-two`.

## Goals / Non-Goals

**Goals:**

- Close finds its Locks exactly as bare unlock does, through code the
  two share, so they can't drift apart.
- Close makes no GitHub read. Its only GitHub call is the comment, so a
  GitHub outage at close no longer leaves Locks held.

**Non-Goals:**

- Sweeping Locks that closes before this change left held. The
  Migration Plan says how to release them.
- Closing the window in which a plan admitted after close's listing
  holds a Lock (see Risks). It predates this change.
- Releasing another pull request's Lock from anywhere: `lock-overview`
  (planned).

## Decisions

```mermaid
sequenceDiagram
    participant GH as GitHub
    participant S as Server (close)
    participant R as Redis
    GH->>S: pull_request closed (#4)
    S->>R: list the Locks under owner/repo/
    alt a Lock cannot be read
        R-->>S: error
        S->>GH: "turnip could not read this pull request's locks, ..."
    else every Lock read
        R-->>S: the repository's Locks
        Note over S: keep those #4 holds, sorted by Project name
        loop each Lock #4 holds
            S->>R: ReleaseOnClose(key, 4)
            R-->>S: released, or pending behind its running Operation
        end
        S->>GH: "Unlocked the following projects since this PR closed:" (when anything is listed)
    end
    S->>R: delete the plan-comment record
```

### 1. The Locks come from the repository's Locks

Close and bare unlock share one unexported helper in
`internal/orchestrator`. It lists the repository's Locks and returns
those this pull request holds, sorted by Project name. A Project's name
comes from its Lock's key, so a Project renamed by moving its directory
is listed under the name it was locked under (`web`, not `frontend`),
as the spec's scenario expects.

**Alternative considered:** keep walking the configuration, and list the
Locks only when it cannot be read.
**Rejected because** a configuration that parses still leaves out a
renamed or removed Project, so the walk would need the listing anyway,
and two sources could disagree about the same pull request.

**Alternative considered:** an index of each pull request's held Locks
in Redis, kept up to date on every acquire and release.
**Rejected because** every transition would have to keep the index
consistent with the Locks, for a lookup one repository-scoped scan
already answers. Bare unlock already runs that scan.

### 2. Read every Lock, then release

The listing reads every Lock before close releases any, and fails as a
whole. So when a Lock can't be read, close releases none and posts the
spec's comment, `turnip could not read this pull request's locks, so
none were released. ...`. The retry is to reopen and close the pull
request.

**Alternative considered:** release the Locks that could be read, and
name the rest.
**Rejected because** `ListLocks` has no partial result, and naming the
rest would need per-Project wording that the specs don't define.

### 3. A release that fails after the listing is logged

`ErrLockedByOtherPR` means the Lock changed hands after the listing.
That's the ordinary case: it's skipped, and not logged as an error,
as today. Any other release error (Redis failing between the two
calls, or contention that outlasts the retries) is logged with the
Lock's key, and its Project is left out of the comment, as today.

**Alternative considered:** list such a Project on its own line, with
the retry.
**Rejected because** it adds rendered text the specs don't have, for a
failure that needs Redis to fail between two calls milliseconds apart.
The retry is the same either way.

## Documentation

- **`docs/using/pull-requests.md`, "What releases a lock":** merging or
  closing releases every lock the pull request holds, whatever its
  `turnip.yaml` says. The page also gives the comment posted when the
  locks can't be read, and its retry.
- **`docs/using/pull-requests.md`, "Closed and merged pull requests":**
  a lock a closed pull request still holds is released by reopening and
  closing it. Today the page says `/turnip unlock`, which is refused on
  a closed pull request.
- **`docs/using/troubleshooting.md`, "Lock contention":** today it says
  to force another pull request's lock with `/turnip unlock` from yours.
  Unlock releases only the commenting pull request's own locks, so the
  advice moves to the holder: unlock on it while it's open, or reopen
  and close it once it's closed, waiting for any checks the reopen
  starts before closing (see Risks). This error predates the change; it
  is fixed here because this change makes reopen and close the recovery.

## Verification

- **The close tests built on the fake lock manager** script which Locks
  the pull request holds through `isLockedByPRFunc` and a `turnip.yaml`.
  They script the listing instead, with `listHeld` from
  `unlock_test.go`:
  - `TestHandlePRClosed_ReleasesOnlyLocksHeldByThisPR`
  - `TestHandlePRClosed_NoLocksHeldPostsNoComment`
  - `TestHandlePRClosed_AlwaysDeletesPlanCommentRecord`
  - `TestHandlePullRequest_ClosedForeignPullRequestStillReleasesLocks`
  - `TestHandlePullRequest_ClosedDraftStillReleasesLocks`
  - `TestHandlePullRequest_ClosedEventStillReleasesLocksWhenNotOpen`

  The fake's own `ListLocks` reports every Lock as held by #99, so a
  test left on it would find none of the pull request's Locks.
- **One new test per new scenario:**
  - an unparsable `turnip.yaml`;
  - a Project the pull request removed;
  - a Project renamed by moving its directory: the comment lists `web`;
  - the Locks unreadable: no release is attempted, the comment reads the
    could-not-read text, and the plan-comment record is still deleted;
  - a pull request client with no `turnip.yaml` at all: the Locks are
    still released, since close fetches nothing.
- **With the real lock manager** (`lock.RedisLockManager` on the test
  Redis, as `concurrentOrchestrator` builds it): Locks held by this
  pull request, by another pull request in the same repository, and by
  the same pull request number in `owner/repo-two`. Close releases only
  the first, so the prefix stops at the repository.
- **The running-close tests** in `close_running_test.go` pass unchanged.
- **The pilot:** merge a pull request that holds a Project's Lock and
  moves that Project's directory. The close comment lists the Project
  under its old name, and another pull request can plan it.

## Risks / Trade-offs

- **A plan admitted after close's listing holds a Lock no event will
  release.** This happens when a push or a reopen is processed alongside
  the close. → It predates this change: today's configuration walk has
  the same window. Reopening and closing again releases it. Retrying
  makes the window likelier, since a reopen plans, so the docs say to
  wait for any checks the reopen starts before closing. Closing the window (close
  marking the pull request closed, so that admission refuses it) would
  be a backlog item.
- **During a Redis outage, the could-not-read comment appears even on a
  pull request that held no Lock.** → Accepted: turnip can't tell, and
  reopening and closing is harmless.
- **A release that fails after the listing leaves its Lock held with no
  mention in the comment.** → It's logged at error level with the Lock's
  key; see Decision 3 for why it's rare.
- **Every close runs one scan.** → The scan covers only the
  repository's keys, the same one bare unlock runs, and closes are far
  rarer than plans.

## Migration Plan

No data changes. Closes before this change may have left Locks held,
and nothing visits those Locks. After deploying, reopen and close each
pull request still holding one. A plan refused with `locked by PR #N`,
where #N is closed, names it. The close then finds its Locks under the
new code.
