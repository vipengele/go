package agent

import (
	"errors"
	"fmt"
)

// Sentinel errors a Store returns. Match them with errors.Is.
var (
	// ErrBusy means the session is held by another Turn. A [BusyError] matches it.
	ErrBusy = errors.New("session is busy")
	// ErrStaleFence means the fence is not the current Claim of its Turn: the Claim's
	// expiry has passed, whether or not another Admit took the Turn over, the Turn was aborted, or
	// the Turn already moved to awaiting acknowledgement.
	ErrStaleFence = errors.New("stale fence")
	// ErrUnknown means the session, or the Turn of a message id, does not exist.
	ErrUnknown = errors.New("unknown session or turn")
	// ErrOutcomeUnknown means a write may or may not have been applied; the caller reads back
	// with Load or repeats Admit before it retries.
	ErrOutcomeUnknown = errors.New("outcome unknown")
)

// BusyError reports that the session is held. Message is the message id of the Turn holding it.
// It matches ErrBusy.
type BusyError struct {
	Session string
	Message string
}

// Error implements error.
func (e *BusyError) Error() string {
	return fmt.Sprintf("session %q is held by the turn of message %q", e.Session, e.Message)
}

// Is reports whether target is ErrBusy.
func (e *BusyError) Is(target error) bool { return target == ErrBusy }
