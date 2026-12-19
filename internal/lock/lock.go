package lock

import (
	"context"
	"time"

	"github.com/turnip-sh/turnip/internal/plugin"
)

// LockState is the lifecycle position of a *held* Lock. The absence of a
// Lock has no LockState: it is the absence of the Redis key, which is what
// the compare-and-set script reads as "" when creating one.
type LockState string

const (
	// StatePlanning means the Lock is held and no successful plan has been
	// recorded against it. Nothing has been established, so releasing it
	// takes nothing from anyone.
	StatePlanning LockState = "planning"

	// StatePlanReady means the recorded plan is believed to describe the
	// delta between current infrastructure and the desired state at the
	// current head commit. It is the only state that admits a mutating
	// Operation.
	StatePlanReady LockState = "plan_ready"

	// StatePlanStale means a plan was recorded and something has since
	// invalidated it — a new commit, a failed re-plan, or a mutating
	// Operation that failed or timed out. The Lock is still held; the plan
	// cannot be applied.
	StatePlanStale LockState = "plan_stale"
)

// RunningOperation is the Operation admitted under a Lock.
type RunningOperation struct {
	ID        string `json:"operation_id"`
	Operation string `json:"operation"`
	// Commit is the commit the Operation runs at, which its Outcome is
	// recorded on: a plan's head, a mutating command's plan commit.
	// Empty on a Lock written before this field existed.
	Commit string `json:"commit,omitempty"`
}

// LockData is the JSON-serialized value stored in Redis/Valkey per Lock.
//
// Every write compares the whole stored value, so a field added here is
// guarded by the compare-and-set without any change to the script.
type LockData struct {
	PRNumber int       `json:"pr_number"`
	LockedAt time.Time `json:"locked_at"`
	LockedBy string    `json:"locked_by"`

	// Running is the Operation admitted under the Lock, written in the
	// same compare-and-set that admitted it. Nil when none is. It counts
	// as running only while its Operation Record exists, which a reader
	// checks outside the script: a record that is gone never comes back.
	Running *RunningOperation `json:"running,omitempty"`

	// ReleasePending is set by a close while an Operation runs. The Lock
	// is deleted when that Operation ends, whatever its result, or by
	// whichever reader finds the Operation no longer running.
	ReleasePending bool `json:"release_pending,omitempty"`

	// State is the Lock's lifecycle position. Empty means the value was
	// written before states existed; DecodedState is what interprets that,
	// and no reader should consult this field directly.
	//
	// It replaced a has_plan boolean, which could say that a plan had been
	// recorded but never whether it was still true — the distinction a
	// push, a failed apply and a timed-out apply all turn on.
	State LockState `json:"state,omitempty"`

	// PlanArgs is the scope the plan ran with. Where Terraform stores a
	// plan file, Helmfile has only the arguments that selected what the
	// diff examined, so those arguments are the artifact.
	PlanArgs []string `json:"plan_args,omitempty"`

	PlanData    []byte               `json:"plan_data,omitempty"`
	PlanSummary plugin.ChangeSummary `json:"plan_summary,omitzero"`

	// PlanUnreported is true when the plan's tool could not report its
	// counts (a quiet Helmfile diff), so PlanSummary's zeros mean nothing.
	PlanUnreported bool `json:"plan_unreported,omitempty"`

	// PlanImageDigest is the sha256 digest of the image the plan ran in,
	// so a mutating Operation runs exactly that image rather than
	// re-resolving a tag. Empty when it could not be read.
	PlanImageDigest string `json:"plan_image_digest,omitempty"`

	// PlanCommit is the commit the recorded plan ran at, and
	// PlanBaseCommit the base branch commit merged into it (empty when
	// there was no base branch). A mutating Operation runs at exactly
	// these. A plan recorded without a commit reads as no plan.
	PlanCommit     string `json:"plan_commit,omitempty"`
	PlanBaseCommit string `json:"plan_base_commit,omitempty"`
}

// DecodedState reports the Lock's state, tolerating a value this build
// does not recognize — including one written before the field existed.
//
// Unrecognized decodes to StatePlanStale rather than StatePlanning, which
// is the conservative answer on both axes that matter. It is not
// StatePlanReady, so nothing unreviewed is applied on the strength of a
// plan whose validity this build cannot vouch for. And it is not
// StatePlanning, which would license releasing the Lock when a plan fails
// — evicting a pull request that may well have established work this
// build simply cannot see.
//
// Deliberately not derived from HasPlan: that field records that a plan
// ran, never that it is still true, so reading it here would promote
// exactly the Locks this slice exists to withdraw.
func (d LockData) DecodedState() LockState {
	switch d.State {
	case StatePlanning, StatePlanReady, StatePlanStale:
		return d.State
	default:
		return StatePlanStale
	}
}

// PlanRecord is everything a plan leaves behind for a mutating Operation
// to replay. Data is optional — a Plugin whose plan produces no artifact
// (Helmfile) stores an empty slice, and the Lock's StatePlanReady rather
// than len(Data) is what reports that a usable plan exists.
//
// ImageDigest is the "sha256:..." digest of the image the plan ran in. It
// is empty when the digest could not be read, and a mutating Operation
// refuses such a record rather than re-resolving a tag.
//
// Unreported is true when the plan's tool could not report its counts (a
// quiet Helmfile diff). Summary is then not shown as counts: a mutating
// Operation replaying the plan renders "succeeded", never "no changes".
//
// Commit is the commit the plan ran at and BaseCommit the base branch
// commit merged into it, empty when there was no base branch. A record
// without a Commit reads as no plan, so a Lock written before commits
// were recorded asks for a re-plan rather than guessing where to apply.
type PlanRecord struct {
	Data        []byte
	Args        []string
	Summary     plugin.ChangeSummary
	Unreported  bool
	ImageDigest string
	Commit      string
	BaseCommit  string
}

// planRecord is the Lock's plan record, or nil when there is none: the
// state is not StatePlanReady, or the record has no commit.
func (d LockData) planRecord() *PlanRecord {
	if d.DecodedState() != StatePlanReady || d.PlanCommit == "" {
		return nil
	}
	return &PlanRecord{
		Data:        d.PlanData,
		Args:        d.PlanArgs,
		Summary:     d.PlanSummary,
		Unreported:  d.PlanUnreported,
		ImageDigest: d.PlanImageDigest,
		Commit:      d.PlanCommit,
		BaseCommit:  d.PlanBaseCommit,
	}
}

// Admission is what admitting an Operation writes in one script: the
// Lock's running Operation, and the Operation Record under its key.
type Admission struct {
	Running RunningOperation
	Record  []byte
}

// AdmitResult says whether an Operation was admitted, and if not, why:
// the holder's number for a lock wait, the running Operation for a
// refusal as already running. A refusal with neither set is one the
// caller's own snapshot already explains (no Lock, its state, no plan).
type AdmitResult struct {
	Admitted   bool
	Transition Transition
	HeldBy     int
	Running    *RunningOperation
}

// Snapshot is a Lock as one read found it, for a caller that must decide
// something outside Redis (fetching the plan's configuration) before
// admitting a mutating Operation. AdmitMutating writes only if the Lock
// still holds exactly the value read here.
type Snapshot struct {
	// Status is the Lock's status, as GetLockStatus would report it.
	Status LockStatus

	// Plan is the recorded plan, or nil when there is none (see
	// PlanRecord on a record without a commit).
	Plan *PlanRecord

	// Running is the running Operation, set only while its Operation
	// Record exists.
	Running *RunningOperation

	// ReleasePending reports that a close is waiting on Running.
	ReleasePending bool

	data LockData
	raw  string
}

// LockStatus is GetLockStatus's return value.
//
// State has two readers, and they must agree: admission decides whether a
// mutating Operation may run, and selection decides which Projects a bare
// one targets. Splitting those conditions is how a bare apply comes to
// gather Projects it then refuses one at a time.
//
// PlanSummary still has none. It is populated anyway because Requirement
// 4.3 specifies that a Lock's status reports the holding PR, the lock
// time, and, when present, the stored plan's ChangeSummary, for the
// lock-status surface Requirement 4's user story describes.
//
// Recorded here because a dead-code sweep will flag it again and the
// obvious move is deletion, which would quietly drop a specified
// contract. It is ahead of its consumer, not left behind by one.
type LockStatus struct {
	Locked      bool
	PRNumber    int
	LockedAt    time.Time
	LockedBy    string
	PlanSummary plugin.ChangeSummary

	// State is the Lock's lifecycle position, already interpreted through
	// DecodedState, so a caller never has to handle an unrecognized value.
	State LockState

	// Running is the Operation running under the Lock, set only while its
	// Operation Record exists.
	Running *RunningOperation

	// ReleasePending reports that a close is waiting on Running. It is
	// only seen while the Operation is live: a read that finds a pending
	// release with no live Operation deletes the Lock.
	ReleasePending bool

	// PlanArgs are the extra arguments the stored plan was scoped with.
	PlanArgs []string
}

// ListedLock is one Lock found by ListLocks: the project key it is
// stored under and its status, as GetLockStatus would report it.
type ListedLock struct {
	ProjectKey string
	Status     LockStatus
}

// LockManager prevents concurrent operations on the same Project and
// carries plan data from a plan operation through to its apply.
//
// Every write is one compare-and-set on the whole stored value, so of
// two writers that read the same Lock exactly one writes, and the other
// re-reads and decides again.
type LockManager interface {
	// AcquireForPlan admits a plan: it creates the Lock in StatePlanning,
	// or, when prNumber already holds it and nothing is running under it,
	// applies EventPlanDispatched. Either way the same write records a's
	// running Operation and its Operation Record.
	//
	// Not admitted, with nothing written, when another pull request holds
	// the Lock (HeldBy) or an Operation is running under it (Running). The
	// Transition reports what the dispatch did, notably StatePlanReady to
	// StatePlanStale, which is how a stored plan is superseded at the
	// dispatch rather than minutes later when the Runner reports.
	AcquireForPlan(ctx context.Context, projectKey string, prNumber int, lockedBy string, a Admission) (AdmitResult, error)

	// Snapshot reads the Lock for a mutating admission. Nil when there is
	// no Lock.
	Snapshot(ctx context.Context, projectKey string) (*Snapshot, error)

	// AdmitMutating admits a mutating Operation over s: prNumber holds
	// the Lock in StatePlanReady with a plan and nothing running. It
	// writes a's running Operation and its Operation Record only if the
	// Lock is still exactly s, and returns ErrLockMoved otherwise, for the
	// caller to snapshot again.
	AdmitMutating(ctx context.Context, projectKey string, prNumber int, s *Snapshot, a Admission) (AdmitResult, error)

	// Apply moves the Lock according to the transition table for the
	// result of operationID, and reports what it did, so the caller can
	// say so on the pull request. The same write clears the running
	// Operation; with a pending release it deletes the Lock instead,
	// whatever the event.
	//
	// plan is recorded when the edge keeps the Lock and a plan is given;
	// it is ignored otherwise. An event for a Lock that no longer exists
	// is a no-op with a nil error, not a failure. An event from an
	// Operation that is not the running one changes nothing and returns
	// ErrNotRunningOperation.
	Apply(ctx context.Context, projectKey string, prNumber int, operationID string, ev Event, plan *PlanRecord) (Transition, error)

	// EndOperation clears operationID as the running Operation without an
	// event, leaving the state as it is, for an Operation refused after
	// admission or abandoned by the sweep. With a pending release it
	// deletes the Lock. Returns ErrNotRunningOperation when operationID
	// is not the running Operation.
	EndOperation(ctx context.Context, projectKey string, prNumber int, operationID string) (Transition, error)

	// Unlock releases prNumber's Lock, unless an Operation is running
	// under it: then nothing is written and that Operation is returned.
	Unlock(ctx context.Context, projectKey string, prNumber int) (Transition, *RunningOperation, error)

	// ReleaseOnClose releases prNumber's Lock for a closed pull request.
	// When an Operation is running under it, the release is left pending
	// until that Operation ends, and the Operation is returned.
	ReleaseOnClose(ctx context.Context, projectKey string, prNumber int) (Transition, *RunningOperation, error)

	// GetLockStatus reports whether projectKey is locked and by whom.
	GetLockStatus(ctx context.Context, projectKey string) (*LockStatus, error)

	// ListLocks returns every Lock whose project key begins with
	// keyPrefix, in no particular order. A failure to read any of them
	// fails the whole call.
	ListLocks(ctx context.Context, keyPrefix string) ([]ListedLock, error)
}
