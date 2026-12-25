package daemon

import (
	"context"
	"log/slog"
	"runtime/debug"
	"slices"
	"time"
)

// EventKind says what an Event reports.
type EventKind string

const (
	// EventRunnerStarting reports that Run is about to call the Runner's Start.
	EventRunnerStarting EventKind = "runner starting"

	// EventRunnerStarted reports that the Runner's Start returned nil, in the start phase or, for a
	// Start the start phase gave up on, during shutdown.
	EventRunnerStarted EventKind = "runner started"

	// EventRunnerStopping reports that Run is about to call the Runner's Stop.
	EventRunnerStopping EventKind = "runner stopping"

	// EventRunnerStopped reports that the stop of a Runner ended without a problem: its Done closed
	// after its Stop with an Err that was nil or reported the cancellation, or a Stop that returned
	// nil found nothing to wait for, since the Runner had exited, or its Start had failed, timed out
	// or ended with a context error. It follows the EventRunnerFailed of a Stop that returned an
	// error or panicked when the Runner then exits so.
	EventRunnerStopped EventKind = "runner stopped"

	// EventRunnerFailed reports a problem of the Runner, with the error Run returns for it as Err:
	// a start failure or start timeout, an exit before shutdown, a panic exit isolated under
	// PanicIsolate, or a stop problem.
	EventRunnerFailed EventKind = "runner failed"

	// EventReloadStarted reports that a reload round of WithReload begins.
	EventReloadStarted EventKind = "reload started"

	// EventReloadApplied reports that every Runner offered the reloaded configuration took it. Its
	// Runners are the names of those Runners, in start order.
	EventReloadApplied EventKind = "reload applied"

	// EventReloadRejected reports that the load of a reload round failed, with its error as Err. No
	// Runner was offered the configuration.
	EventReloadRejected EventKind = "reload rejected"

	// EventReloadFailed reports that the Reload of the Runner failed, panicked or overran the
	// round's deadline, with the error Run returns as Err; it begins shutdown. A deadline that
	// passes between two Reloads names the Runner whose Reload is not called.
	EventReloadFailed EventKind = "reload failed"

	// EventUpdateBooted reports that the Boot of the update guard of WithUpdateGuard returned with
	// no rollback, with Boot's error as Err, which then ends Run.
	EventUpdateBooted EventKind = "update booted"

	// EventUpdateRolledBack reports that the Boot of the update guard rolled the update back, with
	// the error of a rollback whose record was not stored as Err.
	EventUpdateRolledBack EventKind = "update rolled back"

	// EventUpdateConfirmed reports that the Confirm of the update guard returned, with its error as
	// Err.
	EventUpdateConfirmed EventKind = "update confirmed"
)

// Event is a notification a Supervisor gives its Observers while it runs.
type Event struct {
	// Kind says what the event reports.
	Kind EventKind

	// Runner is the name of the Runner the event concerns, empty for a reload or update event that
	// concerns none.
	Runner string

	// Runners is the names of the Runners that took the configuration of an EventReloadApplied,
	// nil for every other event.
	Runners []string

	// Err is the error the event reports, nil when it reports none. That of an EventReloadRejected
	// may quote a configuration value, a secret included: an Observer that records it redacts it.
	Err error

	// Time is when the event happened, read from the Supervisor's clock.
	Time time.Time
}

// Observer receives the Events of a Supervisor. Run calls Observe synchronously, on the goroutine
// that sees the event. The events of the start phase, of the running phase and of each reload round
// and update come with the run's context, which no phase deadline cancels. The events of the stop
// phase (EventRunnerStopping and the stopped, failed and late started events that follow it) come
// with the grace period's context, which never reports the run's cancellation and is cancelled
// when the grace period ends. Either way Observe must return promptly whatever its context: an
// Observe that blocks delays Run for as long as it blocks, and one that never returns keeps Run
// from returning. The time it takes counts against the start timeout, reload deadline or grace
// period of the phase that gives the event, so a later check of that deadline can make Run return
// ErrStartTimeout, ErrReloadTimeout or ErrStopTimeout. That includes the Observe of the last
// EventRunnerStarted of the start phase, which can make Run return ErrStartTimeout and skip
// readiness, and of a late EventRunnerStarted in the stop phase, which can make it return
// ErrStopTimeout; only an Observe of the event that ends a reload round or of the stop phase's last
// event delays Run with no such error. Calls may come from more than one goroutine, so an
// Observer must be safe for concurrent use. A panic in Observe is recovered and logged; it is never
// a Runner's failure, no PanicPolicy applies to it and it never changes what Run returns.
type Observer interface {
	Observe(ctx context.Context, e Event)
}

// msgObserverPanicked is the message of the record, at Error with no "runner", logged for a panic
// in an Observer: the kind of the event it was given under "event", the panic value under "panic"
// and the stack of the panicking goroutine under "stack".
const msgObserverPanicked = "observer panicked"

// observe gives e, stamped with the Supervisor's clock, to every Observer in turn, each with a copy
// of e.Runners so that one Observer's edit never reaches the next. It does nothing without an
// Observer.
func (s *Supervisor) observe(ctx context.Context, e Event) {
	if len(s.observers) == 0 {
		return
	}
	e.Time = s.clock.Now()
	for _, o := range s.observers {
		ev := e
		if e.Runners != nil {
			ev.Runners = slices.Clone(e.Runners)
		}
		s.observeOne(ctx, o, ev)
	}
}

// observeOne gives e to o and logs a panic in it, so one Observer's panic never keeps the next
// from the event nor reaches Run.
func (s *Supervisor) observeOne(ctx context.Context, o Observer, e Event) {
	defer func() {
		if v := recover(); v != nil {
			s.log.LogAttrs(ctx, slog.LevelError, msgObserverPanicked,
				slog.String("event", string(e.Kind)), slog.Any("panic", v), slog.String("stack", string(debug.Stack())))
		}
	}()
	o.Observe(ctx, e)
}

// runnerFailed gives the Observers an EventRunnerFailed of the Runner called name with err, and
// returns err.
func (s *Supervisor) runnerFailed(ctx context.Context, name string, err error) error {
	s.observe(ctx, Event{Kind: EventRunnerFailed, Runner: name, Err: err})
	return err
}

// observedGuard is an UpdateGuard that gives the outcome of each Boot and Confirm of g to observe.
type observedGuard struct {
	g       UpdateGuard
	observe func(ctx context.Context, e Event)
}

func (o observedGuard) Boot(ctx context.Context) (bool, error) {
	rolledBack, err := o.g.Boot(ctx)
	kind := EventUpdateBooted
	if rolledBack {
		kind = EventUpdateRolledBack
	}
	o.observe(ctx, Event{Kind: kind, Err: err})
	return rolledBack, err
}

func (o observedGuard) Confirm(ctx context.Context) error {
	err := o.g.Confirm(ctx)
	o.observe(ctx, Event{Kind: EventUpdateConfirmed, Err: err})
	return err
}
