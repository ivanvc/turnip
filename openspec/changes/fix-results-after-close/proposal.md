# Proposal

## Why

Found in the pilot on 2026-12-17. A pull request was merged while its
commented `diff` for `web` ran. The close comment listed
`web (released once its running diff finishes)`, and the Lock was
released when the diff finished, as `locking` requires. But the diff's
results comment, posted after the merge, reads like a plan on an open
pull request, and a plan normally takes a Lock:

- Collapsed, it shows only the verdict and the section's summary. The
  release is mentioned only inside the folded section, after the whole
  output, as a generic `Lock released.` note that no row of `locking`'s
  note table defines.
- It offers `Re-plan it: /turnip diff web`, which turnip refuses on a
  closed pull request.

So a reader can't tell whether the pull request still holds a lock
without expanding every section.

## What Changes

- **The footer speaks for the whole pull request, and reports released
  Locks** (decided 2026-12-17). The footer, at the end of the last
  comment body and outside every section, today names only the
  comment's own Projects still locked, and appears only when one is. It
  will name every Lock the pull request holds, found the way bare
  `/turnip unlock` finds them, and the Locks this comment's results
  released, on open and closed pull requests alike. Three reasons: a
  successful apply's release is folded away today just as the close's
  is; the comment that named another Project may be collapsed as
  outdated (`TURNIP_MINIMIZE_OUTDATED_PLAN_COMMENTS`); and the footer's
  bare `/turnip apply` and `/turnip unlock` already act on every Lock
  the pull request holds ("Bare command defaults", "Unlock command"),
  not just the ones it names. On an open pull request it reads:
  - `` This pull request released its lock on `web`. It still holds a
    lock on `api` until applied or released. ``, then the commands as
    today;
  - `` This pull request released its lock on `web` and holds no other
    locks. `` when none remain;
  - nothing, as today, when it holds no Lock and the comment released
    none.
  The footer is a snapshot taken when the comment is posted: another of
  the pull request's Operations finishing moments later changes it, and
  that Operation's own comment then shows the new state.
- **On a closed pull request, the footer ends every results comment**,
  whatever the comment's own Projects did:
  - `This pull request is closed and holds no locks.` once none of its
    Locks remain;
  - `` This pull request is closed. Its lock on `api` is released once
    its running apply finishes. `` while the close still waits on
    another Project's running Operation;
  - `` This pull request is closed. It still holds a lock on `web`.
    Reopen and close the pull request to release it. `` when the close
    could not release it (it could not read the Locks; `locking`, "The
    Locks cannot be read at close").
- **A closed pull request's results offer no command.** No section
  offers `Apply just this project`, `Re-plan it` or `Release its lock`,
  and the footer offers neither `/turnip apply` nor `/turnip unlock`:
  turnip refuses every command on a closed pull request
  (`pull-request-lifecycle`, "Closed pull requests are refused on the
  comment path").
- **The close's release gets its own note.** A Lock released because
  the pull request closed while its Operation ran gets `Lock released:
  the pull request was closed while this <operation> ran. This project
  is free for another pull request to plan against.`, whatever the
  Operation reported. It replaces today's generic `Lock released.`
  note, which the table doesn't define (it says every other transition
  carries no note).

## What you'll see

A pull request is merged while its commented `diff` for `web` runs. The
diff then finishes with no changes, and its results comment is posted:

| | Visible without expanding | Inside `web`'s section, after the output |
|---|---|---|
| Today | `No changes in web.`, then ▸ ✅ `web`: diff, no changes | `Lock released. This project is free for another pull request to plan against.`, then `- Re-plan it: /turnip diff web` |
| After | the same, then `This pull request is closed and holds no locks.` | `Lock released: the pull request was closed while this diff ran. This project is free for another pull request to plan against.`, and no commands |

The same close while `api`'s apply also runs, from another trigger. The
diff for `web` finishes first:

| | Footer of `web`'s results comment | Footer of `api`'s, when its apply finishes |
|---|---|---|
| Today | none | none |
| After | `` This pull request is closed. Its lock on `api` is released once its running apply finishes. `` | `This pull request is closed and holds no locks.` |

On an open pull request, the automatic plan locked `web` and `api`, and
`/turnip apply web` then succeeds:

| | Footer of the apply's comment |
|---|---|
| Today | none, since `web` is no longer locked; `Lock released: the operation completed.` only inside the folded section, and `api` not mentioned |
| After | `` This pull request released its lock on `web`. It still holds a lock on `api` until applied or released. ``, then `` `/turnip apply` or `/turnip unlock` `` |

## Not in this change

- A lock state on each section's collapsed summary line: not planned,
  since the footer gives the answer in one place (decided 2026-12-17).
- An `already running` refusal shown as a failed section (`pr-comment`,
  "Refused Projects still reported"), and a sign that a commented
  Operation has started before its result: neither is planned yet.
- The close comment's own wording (`Unlocked the following projects
  since this PR closed`): unchanged.
- Whether results are posted on a closed pull request at all: they still
  are (`locking`, "Results for a Lock that has moved on").

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `pr-comment`: "Section trailer and next steps" offers no command on a
  closed pull request; "Footer" names every Lock the pull request holds
  and the Locks the comment's results released, and on a closed pull
  request ends every results comment, without commands.
- `locking`: "Results report what happened to the Lock" gains a row for
  a Lock released because the pull request closed while its Operation
  ran, replacing the undefined generic note.

## Impact

- `internal/github` (`comment.go`, `types.go`): the footer and next
  steps; the comment learns whether its pull request is closed and
  which Locks the pull request holds.
- `internal/orchestrator` (`result.go`, `sweep.go`, `lockstate.go`):
  before posting a results comment, list the pull request's Locks with
  the helper that close and bare `/turnip unlock` share: one listing of
  the repository's Locks per results comment. Learn that the pull
  request is closed; the design decides where that comes from (the
  Lock's pending release, or GitHub). The note for the close's release
  is added.
- `internal/lock`: a release caused by the close is told apart from
  other releases (a `Transition` today says only that it released).
- `docs/using/pull-requests.md`: the results comment's footer, and
  closed pull requests.
- Tests for each case in "What you'll see".

## Dependencies

- Builds on `fix-lock-release-on-close` (archived 2026-12-16): the
  close's pending release and the shared listing of a pull request's
  Locks.
- Overlaps no open change: none modifies `pr-comment`, or `locking`'s
  "Results report what happened to the Lock".
- Nothing depends on it.
