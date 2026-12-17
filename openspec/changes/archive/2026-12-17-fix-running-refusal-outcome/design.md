# Design

## Context

See `proposal.md` for why. The code today:

- **Admission:** a plan acquires its Project's Lock through
  `AcquireForPlan` (`internal/orchestrator/execute.go`). When this pull
  request's Lock names a running Operation whose Operation Record
  exists, the admission result returns that Operation (its id and name),
  and the plan is refused through `reject`.
- **Recording the refusal:** for a plan, `reject` writes `refusalEntry`
  to the pull request's record with `recordOutcome`, which republishes
  `turnip`. Since `fix-running-refusal-check`, it creates no Project
  check for this refusal.
- **Whose Operation it is:** a running refusal always names this pull
  request's own Operation. When another pull request holds the Lock,
  the refusal is a lock wait instead.
- **One builder for both:** `admission` (`execute.go`) builds the
  Operation Record and the Lock's running Operation together, for a plan
  and for a mutating command. The record's `Commit` is the commit the
  Operation's Outcome is recorded on: the head for a plan, and its
  plan's commit for a mutating command.
- **The race:** a result clears the Lock's running Operation
  (`locks.Apply`), then records its Outcome (`recordFinishedOutcome`),
  and the finalized Operation's record is deleted. A plan refused just
  before that result can therefore write its refusal after the result's
  Outcome.

## Goals / Non-Goals

**Goals:**

- The refused plan decides from the same Lock read that refused it, so
  nothing that happens afterward can change the answer: neither the
  running Operation's result nor the deletion of its record.
- The refusal path makes no new Redis or GitHub call.

**Non-Goals:**

- The record's last-writer-wins writes in general. No other write is
  known to land after a finished Operation's Outcome on its commit.
- A refused mutating command, which records nothing today and is
  unchanged.

## Decisions

```mermaid
sequenceDiagram
    participant C as Collaborator
    participant S as Server
    participant R as Redis
    C->>S: /turnip diff web (head A)
    S->>R: AcquireForPlan(web, admission naming commit A)
    R-->>S: refused: diff running, commit A
    S->>C: row: `diff` is already running for this project; try again once it finishes
    alt running commit is A, the refused plan's own
        Note over S: record nothing; the running plan's result sets the Outcome
    else another commit, or a Lock that names none
        S->>R: write web: not planned, diff running (on A)
        S->>C: republish turnip
    end
```

### 1. The Lock carries the running Operation's commit

`RunningOperation` gains the commit. `admission` sets it from the same
value as the Operation Record's `Commit`, and the admission's
compare-and-set writes it with the id and name. Admission results and
snapshots return it as they already return the id and name. Since
`admission` serves both plans and mutating commands, a running apply
carries its plan's commit as well.

```go
// RunningOperation is the Operation a Lock names as running under it.
type RunningOperation struct {
	ID        string `json:"operation_id"`
	Operation string `json:"operation"`
	// Commit is the commit the Operation runs at, which its Outcome is
	// recorded on: a plan's head, a mutating command's plan commit.
	// Empty on a Lock written before this field existed.
	Commit string `json:"commit,omitempty"`
}
```

**Alternative considered:** read the commit from the running
Operation's Operation Record, by the id the Lock names (what the
proposal's Impact first said).
**Rejected because** the race is exactly when that read fails. Once
the running plan's result lands, its record is finalized and deleted.
A refusal handled in that window would find no record and fall back to
recording `not planned`, over the plan's Outcome. The `merge-check`
scenario "The running plan finishes first" forbids that.

**Alternative considered:** never record a refusal of a commented plan,
and decide by trigger instead of commit.
**Rejected because** a comment can land on a newer commit than a
running apply (a push, then a comment), and there the refusal must
record, or that commit could merge unplanned.

### 2. The refused plan compares in `reject`

The running refusal carries the running Operation's commit beside its
name. `reject`'s plan branch skips `recordOutcome` when that commit
equals the refused plan's commit, which is the head, the commit its
record is keyed by. An empty commit (a Lock written before this change)
records as today, as the spec says for a commit that cannot be read.
The comment row is unchanged, and so is the absence of a Project check.

**Alternative considered:** return at the admission site without
calling `reject`.
**Rejected because** `reject` also builds the comment row and logs the
refusal. Skipping it would drop the reply, not just the record.

## Documentation

- **`docs/using/troubleshooting.md`, "An operation is already
  running":** only a refusal on a newer commit (a push while the
  operation runs) records `not planned, apply running`. The `turnip`
  check shows it once the check is published on that commit; until
  then GitHub shows a required `turnip` as "Expected". A plan commented
  on the same commit leaves `turnip` as it was, and the running
  operation's result updates it. Today's page says the check shows it in
  every case, which is not so before the check is published.
- **`docs/using/pull-requests.md`, "Red means the author has something
  to fix":** the sentence on a plan refused because an operation is
  running gets the same qualification.

## Verification

- **`internal/lock`:** a plan refused by a running Operation gets that
  Operation's commit in its admission result, and a snapshot returns it
  too. A Lock stored without the field decodes with an empty commit.
- **`TestConcurrentOperations_PlanCommentedWhileTheAutomaticPlanRuns`**
  also asserts that the refusal leaves `web`'s entry and the `turnip`
  check untouched, and that the plan's result then sets the entry.
- **One new test per new `merge-check` scenario:**
  - `web` applied, so `turnip` passed; a plan running on that commit; a
    commented plan refused: no `turnip` check run is created or
    updated, and the entry still reads applied;
  - the apply of the head's plan running; a commented plan refused: the
    entry is unchanged, then reads applied after the apply's result;
  - the race: the Lock reports a plan running at the head while the
    record already holds that plan's Outcome (its result recorded
    first); a commented plan refused: the entry is still the plan's;
  - a running Operation whose Lock names no commit: the refusal
    records `not planned, apply running`.
- **The tests of a refusal on a newer commit pass unchanged:**
  `TestConcurrentOperations_PushDuringAnApply` and
  `TestPinnedFlow_PushDuringPlanThenApplyRunsAtThePlan`.
- **The pilot:** after an apply, comment `/turnip diff` twice on the
  same commit. The second comment leaves `turnip` passed, and the first
  plan's result updates it.

## Risks / Trade-offs

- **Operations running across the deploy have Locks that name no
  commit.** → Their refusals record as before, until those Operations
  finish; nothing else changes.
- **The commits are compared as strings.** → Both are full SHAs from the
  same source: the head the plan was dispatched at, and the Operation
  Record's `Commit`, which `admission` copies into the Lock.

## Migration Plan

None. A Lock written before this change names no commit, and its
refusals record as today.
