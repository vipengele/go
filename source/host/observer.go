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

// EventKind says what an Event reports. This package emits none of the reload and update kinds,
// which a member gives through Host.Observe, as those of UseReload and UseUpdateGuard of
// go.vipengele.org/daemon do.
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
	// has exited all the same. Once the grace period is spent it also reports a member other than a
	// Group that had exited before its Stop was called: that Stop is not waited for, so its error
	// or panic is not reported.
	EventMemberStopped EventKind = "member stopped"

	// EventMemberFailed reports a problem of the member as Err: a start failure or timeout, an exit
	// that is not a success, a panic isolated under PanicIsolate, or a stop problem. A failure in a
	// Group is reported for the member and again for each Group around it.
	EventMemberFailed EventKind = "member failed"

	// EventMemberStatus reports that the Status of the member changed to the Event's Status, from the
	// first one after StateStarting to a final one. For one the Host sets it comes before the event of
	// what happened, such as EventMemberFailed. Reports a member makes concurrently may be observed in
	// another order than they took effect in: Host.Status has the latest.
	EventMemberStatus EventKind = "member status"

	// EventReady reports, once, that every member added has started, that none is held to be
	// started and that no Task that could add one is running. A member that has started may still be
	// waiting (StateWaiting). It never comes once a held batch was dropped.
	EventReady EventKind = "ready"

	// EventStopping reports that the stop phase begins, before any EventMemberStopping, with the
	// failure that stops everything as Err, nil when it is no failure.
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

	// EventUpdateBooted reports that the check for a pending update at start rolled nothing back,
	// with the check's error as Err.
	EventUpdateBooted EventKind = "update booted"

	// EventUpdateRolledBack reports that a pending update was rolled back, with the error of a
	// rollback that was not recorded as Err.
	EventUpdateRolledBack EventKind = "update rolled back"

	// EventUpdateConfirmed reports that the confirmation of a pending update, if there is one, has
	// returned, with its error as Err.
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

	// Status is the Status of the member in an EventMemberStatus, the zero Status for every other
	// event.
	Status Status

	// Err is the error the event reports, nil when it reports none. That of an EventReloadRejected
	// may quote a configuration value, a secret included: an Observer that records it redacts it.
	Err error

	// Time is when the event happened, read from the clock of WithClock.
	Time time.Time
}

// Observer receives Events. One given to WithObserver receives them all. A member that is an
// Observer receives them from when the Group or Host holding it begins to start its members, so
// before its own Start, and until the end, so after its own Stop.
//
// Observe is called synchronously by what sees the event, and by more than one goroutine when there
// are Groups or a member calls Host.Observe, so it must return promptly and be safe for concurrent
// use: the time it takes counts against the start timeout or the grace period, and one that never
// returns keeps the members from being stopped. An EventMemberStatus for what a member reported comes
// on the goroutine that reported it. In the stop phase ctx is the grace period's, but for such an
// event; before it, and for that one, ctx carries the run's values and is never cancelled. A panic in Observe is recovered and
// logged, and is never a member's failure.
type Observer interface {
	Observe(ctx context.Context, e Event)
}

// msgObserverPanicked is the message of the record logged, at Error, for a panic in an Observer.
const msgObserverPanicked = "observer panicked"

// tree is what every engine of one tree of members shares: the settings, the Observers and, under a
// Host, what was added to it and the Tasks that decide what becomes of that.
type tree struct {
	settings

	// live is done from the moment everything is to stop: the run's context was cancelled or end was
	// called. Every engine of the tree judges exits by it, so one that follows from the stop is no
	// failure in a Group either, whose own turn to stop may come later. Both are set by begin, and
	// live is nil until then.
	live context.Context
	end  context.CancelFunc

	// wake receives a value when the last running Task has exited, for the Host's engine.
	wake chan struct{}

	// mu guards the fields below, live and end. members is the members that are Observers.
	mu      sync.Mutex
	members []Observer

	// added is the members the Host starts with and those of the batches released since; held is
	// the batch to come.
	added []Service
	held  []Service

	// statuses is the Status of every member whose Start was called, at any depth, in start order.
	statuses []*MemberStatus

	// tasks counts the Tasks running at any depth, companions left out, and starting the members
	// that may be one and whose Start has not returned. unsure is set when held was added to while
	// only starting showed that a Task was running.
	tasks    int
	starting int
	unsure   bool

	// spoiled is set by a Task that panicked under PanicIsolate while members were held, until the
	// next release, which drops what is held, so held is never empty while it is set; dropped is set
	// once one did.
	spoiled bool
	dropped bool

	// announced is set once EventReady is due.
	announced bool

	// late is the failure that fail recorded, and groupProblem that of stopFor.
	late         error
	groupProblem error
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

// observe gives e, stamped with the clock, to every Observer in turn, each with a copy of
// e.Members so that one Observer's edit never reaches the next.
func (t *tree) observe(ctx context.Context, e Event) {
	e.Time = t.clock.Now()
	t.mu.Lock()
	observers := slices.Concat(t.observers, t.members)
	t.mu.Unlock()
	for _, o := range observers {
		ev := e
		ev.Members = slices.Clone(e.Members)
		observeOne(ctx, o, ev)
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
