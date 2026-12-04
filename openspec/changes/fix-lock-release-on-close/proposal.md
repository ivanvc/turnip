# Proposal

## Why

Closing or merging a pull request releases its Locks by walking the
Projects in the head commit's configuration. A Project the pull request
renamed or removed keeps its Lock forever (and a Project's name defaults
to its directory, so moving a directory renames it), and if the
configuration cannot be fetched or parsed at close, nothing is released
at all; it is only logged.

Nothing releases such a Lock afterward. A comment on a closed pull
request runs nothing, `/turnip unlock` from another pull request
releases only that pull request's own Locks, and no event remains. Every
other pull request touching the Project waits on a closed one until
someone deletes the Lock in Redis by hand.

## What Changes

- Closing finds every Lock the pull request holds among the repository's
  Locks themselves, as unlock already does, and releases each; it no
  longer reads the configuration at all
- The close comment lists every Project released, and, as
  `fix-concurrent-operations` words it, every Project whose release
  waits for its running Operation to finish
- When the Locks cannot be read, nothing is released and the close
  comment says so, with the way to try again (reopening and closing the
  pull request), rather than the failure being only logged

## Capabilities

### New Capabilities

### Modified Capabilities
- `locking`: close releases every Lock the pull request holds, found
  from the Locks, and says when it cannot read them
- `pull-request-lifecycle`: close no longer reads the configuration

## Impact

`internal/orchestrator` close handling, reusing `ListLocks` and
`ReleaseOnClose`; `docs/using/pull-requests.md` ("What releases a lock").
No change to `internal/lock`.

## Dependencies

- **Builds on the archived `fix-concurrent-operations`** (2026-12-04),
  which modified the two requirements this change modifies ("What
  releases a Lock" and "Closing cleans up"), adding the deferred release
  of a Lock whose Operation runs; this change's deltas are written on
  that text, now the main specs'.
- **Builds on the archived `fix-unlock-without-config`** (2026-11-04),
  which added the way to find a pull request's Locks without the
  configuration (`ListLocks`); close reuses it.
- **`lock-overview` (planned) depends on this.** It lists held Locks
  too, with the same listing.
