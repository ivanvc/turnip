# Design

## Context

See `proposal.md` for why; the specs state the behavior. This document
covers where it lives.

Today:

- A Lock is one JSON value at `lock:<owner>/<repo>/<project>`, created
  with `SET NX` and changed by a Lua compare-and-set on its pull
  request and state, so the transition table stays in Go
  (`internal/lock`).
- Dispatching an Operation (`internal/orchestrator`) admits it
  (`AcquireForPlan` for a plan; reads of the Lock and its plan for a
  mutating command), then creates the check run, then the Operation
  Record (`operation:<id>`, 25-hour TTL), then the Runner Job. A result
  or the sweep applies a Lock event by project key and pull request,
  with no notion of which Operation sent it.
- The Job carries `TURNIP_COMMIT_SHA` (the head at dispatch) and
  `TURNIP_BASE_REF` (the base branch's name). The clone fetches the
  first by SHA and the second by name, and merges them.
- The trigger's `pr.HeadSHA` feeds a mutating command's configuration,
  check and `turnip` record, which is why all three land on the head.
- Redis is one `*redis.Client`, never a cluster, so one script may
  write several keys.

## Goals / Non-Goals

Beyond the specs:

- **Goals:** no new Redis key per Project; no change to the proto or to
  what the Runner decides; the Lock's transition table unchanged.
- **Non-goals:** Redis Cluster key co-location; a queue for refused
  Operations (`operation-scheduling`).

## Where each commit comes from

| | Plan | Mutating command |
|---|---|---|
| Commit checked out | the head, at dispatch | the plan record's commit |
| Base branch commit merged | the branch's tip, resolved at dispatch (Decision 8) | the plan record's base commit |
| Configuration read at | the head | the plan record's commit (Decision 9) |
| Check created on | the head | the plan record's commit |
| `turnip` record written | the head | the plan record's commit |
| "the pull request's head" in the trailer | | the head when the command was given |

The Operation Record carries the commit and base commit an Operation
runs against, and everything downstream reads them from it: the Job,
the check, the Outcome, and, for a plan, the plan record. The Runner
never chooses a commit.

## The Lock value

| Field | Change | Meaning |
|---|---|---|
| `pull_request_url` | removed | the blocked note names `#N` instead (Decision 10) |
| `running` | added | `{operation_id, operation}` of the Operation admitted under the Lock; absent when none |
| `release_pending` | added | set by a close while an Operation runs; the Lock is deleted when that Operation ends |
| `plan_commit` | added | the commit the recorded plan ran at |
| `plan_base_commit` | added | the base branch commit merged into it; empty when there was no base branch |

The remaining fields, the states and the transition table are
unchanged.

## Decisions

### 1. The running Operation is a field of the Lock

Admission, the state change and the running Operation are written in
one value, so a single compare-and-set decides all three, and unlock,
close and the next admission see them together.

- **Alternative considered:** a separate `running:<project>` key.
  **Rejected because:** ownership and the running Operation would then
  be two keys that must agree, every decision would read both, and
  admission would need a two-key compare-and-set anyway.

### 2. One compare-and-set on the whole value

The state-only compare-and-set becomes a compare on the whole stored
value: a writer sends the value exactly as it read it, and the write
happens only if Redis still holds it. A value that moved is re-read and
the decision made again, up to the five attempts the spec allows.
Creating a Lock is the same script with "absent" as the value read, so
`SET NX` goes too.

```lua
-- KEYS[1] = lock:<project key>
-- KEYS[2] = operation:<id>, present only when admitting
-- ARGV[1] = the Lock's value as read ("" when it was absent)
-- ARGV[2] = its new value ("" deletes it)
-- ARGV[3] = the Operation Record; ARGV[4] = its TTL in milliseconds
-- Returns 1 when written, 0 when the Lock changed since it was read.
local current = redis.call('GET', KEYS[1]) or ''
if current ~= ARGV[1] then
  return 0
end
if ARGV[2] == '' then
  redis.call('DEL', KEYS[1])
else
  redis.call('SET', KEYS[1], ARGV[2])
end
if KEYS[2] then
  redis.call('SET', KEYS[2], ARGV[3], 'PX', ARGV[4])
end
return 1
```

- **Alternative considered:** adding the running Operation to the
  fields the existing script compares. **Rejected because:** each
  future field would need adding there too, and a forgotten one is a
  lost update; comparing the whole value is simpler and strictly
  stronger, and still a compare-and-set on the pull request and state,
  as the spec requires.

### 3. Admission writes the Operation Record

The script that sets `running` also writes the Operation's record
(`KEYS[2]`), so the Lock never names an Operation whose record does not
exist yet. The record is built before admission, with everything but
the check run's id and the Job's name; both are added afterward with
the TTL kept, as the Job's name already is. Records are no longer
created anywhere else.

- **Alternative considered:** creating the record first and deleting
  it when admission is refused. **Rejected because:** a crash between
  the two leaves a record for an Operation that never ran, which the
  sweep then reports as one that never started.
- **Alternative considered:** treating a running Operation without a
  record as running for a short grace after admission. **Rejected
  because:** it needs a clock in the Lock, and contradicts the spec's
  "only while its Operation Record exists".

### 4. Liveness is the record's existence, checked outside the script

When a reader finds `running` set, it checks whether
`operation:<operation id>` exists. A missing record cannot come back
(records are only written by admission, under a fresh id), so the check
need not be atomic with the write: the compare-and-set still guards the
value, and an Operation found gone stays gone. Finalization applies the
Lock event before deleting the record, so a finished Operation's entry
is cleared before its record goes, and so is an abandoned one
(Decision 6); a record goes missing first only by expiring, or by a
crash between those steps.

The lock manager is constructed with the function that maps an
Operation id to its record key. That is the whole of what
`internal/lock` knows about records.

### 5. A mutating command is admitted over a snapshot

A mutating command needs the plan's commit before it can fetch that
commit's configuration and check it, and a network call does not belong
inside a Redis script. So it reads a snapshot, decides, fetches, and
admits only if the Lock is unchanged:

```mermaid
sequenceDiagram
    participant O as Orchestrator
    participant L as Lock (Redis)
    participant G as GitHub
    participant K as Kubernetes
    O->>L: Snapshot(web)
    L-->>O: this PR, plan_ready, plan at A with base M1, nothing live running
    O->>G: turnip.yaml at A (skipped when A is the head)
    O->>O: override and image checks on A's web
    O->>L: AdmitMutating(snapshot, running, record)
    alt the Lock changed since the snapshot
        L-->>O: moved: snapshot again, up to five attempts
    else unchanged
        L-->>O: admitted, record written
        O->>G: check turnip/apply/web on A
        O->>K: Runner Job (commit A, base M1)
    end
```

A plan needs no fetch between reading and writing, so `AcquireForPlan`
keeps its loop inside the lock manager:

```mermaid
flowchart TD
    P[plan for web] --> E{Lock?}
    E -- none --> N[create it: planning, running, record]
    E -- another pull request --> W[refuse: lock wait]
    E -- this pull request --> R{a running Operation whose record exists?}
    R -- yes --> X[refuse: already running]
    R -- no --> D[plan dispatched transition, running, record]
```

- **Alternative considered:** `WATCH` on the Lock across the GitHub
  fetch. **Rejected because:** it holds a Redis transaction open across
  a network call to GitHub, and retries the same way the snapshot does.

### 6. Events name their Operation

A result, the sweep and a refusal after admission pass the Operation's
id. The event is applied, and `running` cleared in the same write, only
when `running` names that Operation. An event from any other Operation
changes nothing and is logged; under one Operation at a time it can
arrive only after a record expired and another Operation was admitted.

A refusal after admission (the record's update, the Job's build or its
creation failing), and the sweep abandoning an Operation after 24
hours, end the Operation with no event: the state is left as it is,
`running` is cleared, then the record is deleted.

### 7. Close defers, unlock refuses

```mermaid
stateDiagram-v2
    [*] --> Idle: Lock created
    Idle --> Running: Operation admitted
    Running --> Idle: its result, the sweep, a refusal, or its record expired
    Running --> ReleasePending: pull request closed
    ReleasePending --> [*]: its result, the sweep, or a refusal deletes the Lock
    Idle --> [*]: unlock, close, or a releasing transition
```

- **Close:** with a live running Operation, the close sets
  `release_pending` and lists the Project as released once that
  Operation finishes; otherwise it deletes the Lock as today. The
  Operation's own event then deletes the Lock, whatever the transition.
- **Unlock:** with a live running Operation, nothing is written and the
  reply lists the Project under "an operation is running"; otherwise it
  deletes the Lock.
- **A pending release whose record has gone:** whichever reader finds
  `release_pending` beside a running Operation that is no longer live
  deletes the Lock, as the Operation's end would have.

Both use the whole-value compare-and-set, so an admission racing them
is seen on the retry.

### 8. The Server resolves the base commit

Before admitting a command's plans, the Server reads the base branch's
tip once through a new GitHub client method (`GetBranchHead`, the
`git/ref/heads/<branch>` endpoint) and puts the commit in each plan's
Operation Record and Job. The Job's `TURNIP_BASE_REF` becomes
`TURNIP_BASE_SHA`; the clone already fetches its head by SHA and does
the same for the base. When the read fails, the plan is refused before
its Lock is taken, as turnip's own failure (a spec amendment, below).

- **Alternative considered:** the Runner reporting the base commit it
  merged with its result. **Rejected because:** it needs a proto field,
  makes the Runner the source of a commit the Server must trust, and
  still leaves the clone needing a commit, not a branch, for a
  mutating command.
- **Alternative considered:** the pull request's `base.sha` from the
  webhook or the API. **Rejected because:** it is not documented as the
  branch's current tip, which is what a plan merges.

### 9. The configuration at the plan's commit is fetched, not stored

Which Projects a command selects is still decided by the head's
configuration. For each selected mutating Project, the Server reads the
configuration at the plan's commit (the head's, already parsed, when
they are the same; otherwise fetched once per commit within the
command), takes the Project by name, and runs the override and image
checks on it. That Project is what the Operation Record stores and the
Job is built from. When it cannot be read or no longer declares the
Project, the command is refused (a spec amendment, below).

- **Alternative considered:** storing the Project's resolved settings
  in the plan record. **Rejected because:** the Lock would carry the
  configuration's schema, and the commit already determines the
  configuration exactly.

### 10. The pull request's URL goes

The Lock, `LockStatus`, `AcquireForPlan` and the Operation Record drop
it (the record's was never read), and the comment's
`BlockingPullRequest` becomes the holder's number. Any future page that
needs a link builds it from the repository and the number.

## The lock package's contract

```go
// RunningOperation is the Operation admitted under a Lock.
type RunningOperation struct {
	ID        string `json:"operation_id"`
	Operation string `json:"operation"`
}

// Admission is what admitting an Operation writes in one script: the
// Lock's running Operation, and the Operation Record under its key.
type Admission struct {
	Running RunningOperation
	Record  []byte
}

// AdmitResult says whether an Operation was admitted, and if not, why:
// the holder's number for a lock wait, the running Operation for a
// refusal as already running.
type AdmitResult struct {
	Admitted   bool
	Transition Transition
	HeldBy     int
	Running    *RunningOperation
}

type LockManager interface {
	AcquireForPlan(ctx context.Context, projectKey string, prNumber int, lockedBy string, a Admission) (AdmitResult, error)
	Snapshot(ctx context.Context, projectKey string) (*Snapshot, error)
	AdmitMutating(ctx context.Context, projectKey string, prNumber int, s *Snapshot, a Admission) (AdmitResult, error)
	Apply(ctx context.Context, projectKey string, prNumber int, operationID string, ev Event, plan *PlanRecord) (Transition, error)
	EndOperation(ctx context.Context, projectKey string, prNumber int, operationID string) (Transition, error)
	Unlock(ctx context.Context, projectKey string, prNumber int) (Transition, *RunningOperation, error)
	ReleaseOnClose(ctx context.Context, projectKey string, prNumber int) (Transition, *RunningOperation, error)
	GetLockStatus(ctx context.Context, projectKey string) (*LockStatus, error)
	ListLocks(ctx context.Context, keyPrefix string) ([]ListedLock, error)
}
```

`Snapshot` carries the decoded Lock (status, plan record, live running
Operation) and the raw value `AdmitMutating` compares against.
`PlanRecord` gains `Commit` and `BaseCommit`; a plan record without a
commit reads as no plan. `GetPlan` and `IsLockedByPR` go, since
mutating admission was their only caller.

## The Operation Record and the Job

| Field | Change | Meaning |
|---|---|---|
| `head_sha` | kept | the pull request's head when the command was given; only the trailer reads it now |
| `commit` | added | the commit the Operation runs at; the Job, the check and the Outcome read it |
| `base_commit` | added | the base branch commit merged into it |
| `project` | kept | now the Project as configured at `commit` |
| `pr_url` | removed | never read |

The Job sets `TURNIP_COMMIT_SHA` from `commit` and `TURNIP_BASE_SHA`
from `base_commit`.

## Rendering

The strings are the specs'. Where they come from:

- A refusal kind for "already running" carries the running Operation's
  name. For a plan it creates the queued check and records the Outcome
  not planned with that name (a `running` field beside `blocked_by` in
  the `turnip` record's entry); for a mutating command it creates
  nothing.
- A mutating command's result carries its plan's commit and the head
  when the command was given, from its record; the trailer compares
  them.
- The unlock reply gains its third list from `Unlock`'s running
  Operation, and the close comment its deferred lines from
  `ReleaseOnClose`'s.
- `docs/using/pull-requests.md` ("When a stored plan stops being
  usable") and the unlock reply in `docs/using/` are rewritten to
  match.

## Spec amendments found while designing

Three failure paths the specs did not name:

- **The base branch cannot be read** (Decision 8): the plan is refused
  before its Lock is taken, with the reason
  `reading base branch <branch>: <error>` (`checkout`), and its check
  completed as `failure` titled `base branch could not be read`
  (`project-checks`). Its Outcome is the existing "turnip's own failure
  before the Runner Job existed".
- **The configuration at the plan's commit cannot be read** (Decision
  9): a mutating command is refused with
  `reading the configuration at <sha>: <error>`, a new row of the
  admission table (`locking`).

## Verification

| What | How |
|---|---|
| Admission | miniredis: two goroutines admitting for one Project, exactly one admitted; a live running Operation refuses a plan and a mutating command; one whose record is gone admits; the record is written only on admission |
| The whole-value compare-and-set | a value changed between read and write is retried and decided again; creation over an existing Lock loses |
| Events | an event from the running Operation clears it with the transition; from another Operation it changes nothing; `EndOperation` clears without a transition; `release_pending` deletes on the running Operation's end |
| Unlock and close | refused and deferred while live; immediate when not, or when the record is gone |
| Pinned commits | an apply of an older plan: the record's commit and base commit, the Job's environment, the configuration fetched at the plan's commit, the check and the Outcome on it, the trailer naming both commits |
| The clone | a base commit fetched by SHA and merged; one that cannot be fetched fails as `clone failed:` |
| A property | rapid: interleaved admissions, results and unlocks for one Project never leave two admitted Operations (`// Feature: fix-concurrent-operations, Property 1: one Operation per Project`) |

## Risks / Trade-offs

- [A push during a long Operation leaves the head unplanned] →
  refusing is the design; the row, the queued check and the `turnip`
  check say so, and merging stays blocked until the author re-plans.
- [Unlock waits for a running Operation, up to its deadline] → bounded
  at 4 hours by `runner-timeouts`; deleting the Job stops the Runner
  gracefully and the Operation is finalized sooner.
- [A base commit removed by a force-push] → the apply fails as
  `clone failed:`, the Lock goes `plan_stale`, and the author re-plans.
- [Extra GitHub reads] → one per command that plans (the base branch),
  and one per distinct older plan commit a mutating command uses.
- [A pull request reopened while its release is pending] → the Lock is
  still released when the Operation ends; the reopened pull request
  plans again.
- [A Project renamed or retooled between the plan's commit and the
  head] → the plan's commit governs what runs; a Project selectable
  only by its old name needs a new plan.

## Migration Plan

None, being pre-1.0. Deploy with no Operation in flight: one admitted
before the change has no `running` entry for its result to clear, and
no record fields for the commits its finalization now reads. Locks
written before the change have no plan commit, so their plans read as
no plan and an apply asks for a re-plan; their URL is dropped at the
next write.
