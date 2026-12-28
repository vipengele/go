package host

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"slices"
)

// ErrServiceExited reports that a Service exited, with a nil Err, before it was told to stop. It is
// a start failure for a Service of NewService that had reported nothing yet.
var ErrServiceExited = errors.New("host: service exited before it was stopped")

// ErrStartTimeout reports that the members did not all start within the start timeout.
var ErrStartTimeout = errors.New("host: start timed out")

// ErrStopTimeout reports that a member did not finish stopping within the grace period.
var ErrStopTimeout = errors.New("host: stop timed out")

// ErrGroupStarted reports that a member was added to a Group that had already started.
var ErrGroupStarted = errors.New("host: member added to a started group")

// ErrLateAdd reports that a member was added to a running Host while no Task was running.
var ErrLateAdd = errors.New("host: member added while no task was running")

// ErrInterrupted reports that a second signal ended Run before everything had stopped.
var ErrInterrupted = errors.New("host: interrupted by a second signal")

// ErrStop is what a member returns, itself or wrapped, to ask for everything to stop. The stop it
// begins is not a failure: the error is not reported. A panic with ErrStop is a panic.
//
// An error that holds anything else beside ErrStop, other than context.Canceled, is a failure and is
// reported whole, as errors.Join(err, ErrStop) is. fmt.Errorf with several %w joins its errors too.
var ErrStop = errors.New("host: stop requested")

// ErrNilFunc is the failure of a Service or Task built with a nil function: the Service fails to
// start, and the Task starts, then exits at once with this error.
var ErrNilFunc = errors.New("host: nil run function")

// errStarted is what a second Start returns.
var errStarted = errors.New("already started")

// PanicError reports a panic recovered from a member. Value is what was passed to panic and Stack
// is the stack of the panicking goroutine.
type PanicError struct {
	Member string
	Value  any
	Stack  []byte
}

// Error names the member and the panic value.
func (e *PanicError) Error() string {
	return fmt.Sprintf("host: %q panicked: %v", e.Member, e.Value)
}

// Unwrap returns the panic value when it is an error, and nil otherwise.
func (e *PanicError) Unwrap() error {
	err, _ := e.Value.(error)
	return err
}

// halt is the cancellation cause of a context the package itself ends because of err. It tells
// that failure from the caller cancelling the context, whatever cause the caller gives.
type halt struct{ err error }

func (h *halt) Error() string { return h.err.Error() }

// outcome is what a member's Start, Stop or Err came to: the error it returned, or, with panicked
// set, the *PanicError recovered from it.
type outcome struct {
	err      error
	panicked bool
}

// guard calls f, a method of the member called name, and returns its outcome. It recovers a panic
// with the stack of the panicking goroutine, so it must run in the goroutine that calls f.
func guard(name string, f func() error) (o outcome) {
	defer func() {
		if v := recover(); v != nil {
			o = outcome{err: &PanicError{Member: name, Value: v, Stack: debug.Stack()}, panicked: true}
		}
	}()
	return outcome{err: f()}
}

// isPanic reports whether the outcome is a recovered panic or an error carrying a *PanicError.
func (o outcome) isPanic() bool {
	var pe *PanicError
	return o.panicked || errors.As(o.err, &pe)
}

// isStop reports whether the outcome asks for everything to stop and holds nothing else but
// cancellations.
func (o outcome) isStop() bool {
	return !o.isPanic() && errors.Is(o.err, ErrStop) && isOnly(o.err, ErrStop, context.Canceled)
}

// isCancellation reports whether the outcome only reports the cancellation of a context.
func (o outcome) isCancellation() bool {
	return !o.isPanic() && isOnly(o.err, context.Canceled)
}

// isContextEnd reports whether the outcome only reports the end of a context.
func (o outcome) isContextEnd() bool {
	return !o.isPanic() && isOnly(o.err, context.Canceled, context.DeadlineExceeded)
}

// holdsContextEnd reports whether the outcome reports the end of a context, alone or beside other
// errors.
func (o outcome) holdsContextEnd() bool {
	return !o.isPanic() && isAny(o.err, context.Canceled, context.DeadlineExceeded)
}

// isOnly reports whether every leaf of err, which may be joined, is one of targets. An error that
// joins nothing is a leaf together with what it wraps, so the Is method of any of them counts.
func isOnly(err error, targets ...error) bool {
	for e := err; e != nil; e = errors.Unwrap(e) {
		if joined, ok := e.(interface{ Unwrap() []error }); ok {
			errs := joined.Unwrap()
			return len(errs) > 0 && !slices.ContainsFunc(errs, func(err error) bool { return !isOnly(err, targets...) })
		}
	}
	return isAny(err, targets...)
}

// isAny reports whether err is one of targets, as errors.Is does.
func isAny(err error, targets ...error) bool {
	return slices.ContainsFunc(targets, func(target error) bool { return errors.Is(err, target) })
}

// stoppedBeforeStart is what Start returns on a member Stop reached first. It wraps
// context.Canceled, so the engine takes it as the end of the start phase, not a start failure.
func stoppedBeforeStart(name string) error {
	return fmt.Errorf("host: %q: stopped before it started: %w", name, context.Canceled)
}
