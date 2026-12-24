package host

import (
	"context"
	"log/slog"
	"runtime/debug"
	"slices"
	"sync"
	"time"

	"go.vipengele.org/commons/logging"
)

// EventKind says what an Event reports.
type EventKind string

const (
	// EventMemberStarting reports that the member's Start is about to be called.
	EventMemberStarting EventKind = "member starting"

	// EventMemberStarted reports that the member's Start returned nil, in the start phase or, for a
	// Start the start phase gave up on, while stopping.
	EventMemberStarted EventKind = "member started"

	// EventMemberStopping reports that the member's Stop is about to be called.
	EventMemberStopping EventKind = "member stopping"

	// EventMemberStopped reports that the member has stopped with nothing left to wait for. It
	// follows the EventMemberFailed of a Stop that returned an error or panicked when the member
	// has exited all the same.
	EventMemberStopped EventKind = "member stopped"

	// EventMemberFailed reports a problem of the member as Err: a start failure or timeout, an exit
	// that is not a success, a panic isolated under PanicIsolate, or a stop problem. A failure in a
	// Group is reported for the member and again for each Group around it.
	EventMemberFailed EventKind = "member failed"

	// EventReady reports, once, that every member added has started, that none is held to be
	// started and that no Task that could add one is running.
	EventReady EventKind = "ready"

	// EventStopping reports that the stop phase begins, before any EventMemberStopping.
	EventStopping EventKind = "stopping"

	// EventReloadStarted reports that a configuration reload begins.
	EventReloadStarted EventKind = "reload started"

	// EventReloadApplied reports that every member offered the reloaded configuration, named by
	// Members, took it.
	EventReloadApplied EventKind = "reload applied"

	// EventReloadRejected reports that the configuration could not be loaded, with the error as
	// Err. No member was offered it.
	EventReloadRejected EventKind = "reload rejected"

	// EventReloadFailed reports that the member failed to take the reloaded configuration, with the
	// error as Err.
	EventReloadFailed EventKind = "reload failed"

	// EventUpdateBooted reports that the check of a pending update at start did not roll it back,
	// with the check's error as Err.
	EventUpdateBooted EventKind = "update booted"

	// EventUpdateRolledBack reports that a pending update was rolled back, with the error of a
	// rollback that was not recorded as Err.
	EventUpdateRolledBack EventKind = "update rolled back"

	// EventUpdateConfirmed reports that a pending update was confirmed, or failed to be with the
	// error as Err.
	EventUpdateConfirmed EventKind = "update confirmed"
)

// Event is a notification of what happens to the members.
type Event struct {
	// Kind says what the event reports.
	Kind EventKind

	// Member is the name of the member the event concerns, empty when it concerns none.
	Member string

	// Members is the names of the members that took the configuration of an EventReloadApplied, nil
	// for every other event.
	Members []string

	// Err is the error the event reports, nil when it reports none.
	Err error

	// Time is when the event happened, read from the clock of WithClock.
	Time time.Time
}

// Observer receives Events. One given to WithObserver receives them all. A member that is an
// Observer receives them from when the Group or Host holding it begins to start its members, so
// before its own Start, and until the end, so after its own Stop.
//
// Observe is called synchronously by what sees the event, and by more than one goroutine when
// there are Groups, so it must return promptly and be safe for concurrent use: the time it takes
// counts against the start timeout or the grace period, and one that never returns keeps the
// members from being stopped. In the stop phase ctx is the grace period's; before it, ctx carries
// the run's values and is never cancelled. A panic in Observe is recovered and logged, and is
// never a member's failure.
type Observer interface {
	Observe(ctx context.Context, e Event)
}

// msgObserverPanicked is the message of the record logged, at Error, for a panic in an Observer.
const msgObserverPanicked = "observer panicked"

// tree is what every engine of one tree of members shares: the settings and the Observers.
type tree struct {
	settings

	// live is done from the moment everything is to stop: the run's context was cancelled or end was
	// called. Every engine of the tree judges exits by it, so one that follows from the stop is no
	// failure in a Group either, whose own turn to stop may come later. Both are set by begin.
	live context.Context
	end  context.CancelFunc

	// mu guards members, the members that are Observers.
	mu      sync.Mutex
	members []Observer
}

// treeKey is the context key under which an engine gives its tree to the Groups it starts, however
// they are wrapped.
type treeKey struct{}

// treeOf returns the tree ctx carries, or one of default settings for a Group started by itself.
func treeOf(ctx context.Context) *tree {
	if t, ok := ctx.Value(treeKey{}).(*tree); ok {
		return t
	}
	s, _ := newSettings() // the defaults alone are never rejected
	return &tree{settings: s, live: context.WithoutCancel(ctx)}
}

// begin makes live, a child of ctx, and returns it. It is called once, before any member starts.
func (t *tree) begin(ctx context.Context) context.Context {
	t.live, t.end = context.WithCancel(ctx)
	return t.live
}

// join has the members that are Observers receive the events that follow.
func (t *tree) join(members []*launched) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, l := range members {
		if o, ok := l.service.(Observer); ok {
			t.members = append(t.members, o)
		}
	}
}

// observe gives e, stamped with the clock, to every Observer in turn.
func (t *tree) observe(ctx context.Context, e Event) {
	e.Time = t.clock.Now()
	t.mu.Lock()
	observers := slices.Concat(t.observers, t.members)
	t.mu.Unlock()
	for _, o := range observers {
		observeOne(ctx, o, e)
	}
}

// observeOne gives e to o and logs a panic in it, so the panic reaches neither the next Observer
// nor the engine.
func observeOne(ctx context.Context, o Observer, e Event) {
	defer func() {
		if v := recover(); v != nil {
			logging.Default().LogAttrs(ctx, slog.LevelError, msgObserverPanicked,
				slog.String("event", string(e.Kind)), slog.Any("panic", v), slog.String("stack", string(debug.Stack())))
		}
	}()
	o.Observe(ctx, e)
}
