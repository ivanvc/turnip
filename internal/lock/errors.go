package lock

import "errors"

var (
	// ErrLockedByOtherPR is returned when an operation targets a Lock held
	// by a PR other than the caller's.
	ErrLockedByOtherPR = errors.New("lock: held by a different PR")

	// ErrLockContended reports that the Lock moved under a caller on
	// every attempt.
	ErrLockContended = errors.New("lock: state changed under the caller too many times")

	// ErrLockMoved is returned by AdmitMutating when the Lock no longer
	// holds the value its Snapshot read. The caller snapshots again and
	// decides again; it owns the retry, because deciding needs a fetch
	// that does not belong inside the lock manager.
	ErrLockMoved = errors.New("lock: changed since it was read")

	// ErrNotRunningOperation is returned by Apply and EndOperation when
	// the Lock's running Operation is absent or is another one. Nothing
	// changed. Under one Operation at a time it arrives only after an
	// Operation Record expired and another Operation was admitted, so the
	// caller logs it rather than failing.
	ErrNotRunningOperation = errors.New("lock: not the running operation")
)
