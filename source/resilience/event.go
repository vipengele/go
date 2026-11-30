package resilience

import "time"

// EventKind says what an Event reports. It is an open set: the constants below name the events
// of the policies in this package, and a policy elsewhere defines its own EventKind value without
// changing the type.
type EventKind string

const (
	// EventAttemptStarted reports that a policy is about to call the operation. Its Attempt
	// carries the Number of the call and no Err or Duration.
	EventAttemptStarted EventKind = "attempt started"

	// EventAttemptFinished reports that a call of the operation returned. Its Attempt carries the
	// Number, the Err and the Duration of the call, and Err repeats the Attempt's Err.
	EventAttemptFinished EventKind = "attempt finished"

	// EventRefused reports that a policy refused a call. Its Err is the *RefusalError the policy
	// returns.
	EventRefused EventKind = "refused"

	// EventTimeout reports that a call's deadline passed before the call returned. Its Err is the
	// *RefusalError for ReasonTimeout.
	EventTimeout EventKind = "timeout"
)

// Event is a notification a policy gives its Listeners while it runs a call.
type Event struct {
	// Policy is the Name of the policy that emitted the event.
	Policy string

	// Kind says what the event reports.
	Kind EventKind

	// Attempt is the call the event concerns; its Number is zero when it concerns none.
	Attempt Attempt

	// Err is the error the event reports, nil when it reports none.
	Err error

	// Time is when the event happened, read from the policy's clock.
	Time time.Time
}

// Listener receives the Events of a policy. A policy calls it synchronously, on the goroutine
// that reaches the event, so a Listener that blocks delays the call it observes; it may be called
// from several goroutines at once when the policy runs concurrent calls.
type Listener func(Event)

// Notify calls each of listeners with e, in order. It calls none when listeners is empty or nil,
// and skips a nil Listener.
func Notify(listeners []Listener, e Event) {
	for _, l := range listeners {
		if l != nil {
			l(e)
		}
	}
}
