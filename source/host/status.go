package host

import (
	"context"
	"fmt"
)

// State is how far a member has got.
type State string

const (
	// StateStarting is a member whose Start was called and that has not said more. The Host sets it.
	StateStarting State = "starting"

	// StateWaiting is a member that works as built and cannot do its work until something outside the
	// program changes, such as a database that is down. The member reports it with Waiting.
	StateWaiting State = "waiting"

	// StateRunning is a member that does its work. The member reports it with Running; for one that
	// reports nothing the Host sets it once Start has returned nil.
	StateRunning State = "running"

	// StateCompleted is a member that ended without a failure: its work is done, it was stopped or it
	// asked for everything to stop. The Host sets it, and it is final.
	StateCompleted State = "completed"

	// StateFailed is a member with a failure, which an EventMemberFailed reports too. The Host sets
	// it, and it is final.
	StateFailed State = "failed"
)

// Status is the state of a member. Two are not compared with ==, which panics when Err holds an
// error of a type that cannot be compared.
type Status struct {
	// State is how far the member has got.
	State State

	// Reason says what a member in StateWaiting waits for, and is empty in any other state. The
	// health checks of go.vipengele.org/daemon serve it as it is, so it holds no secret.
	Reason string

	// Err is the failure of a member in StateFailed, and nil in any other state.
	Err error
}

// Waiting returns the Status of a member that waits for reason, something outside the build: a
// database that is down, a peer that does not answer. What a new build can get wrong by itself is no
// reason to wait: the member returns that error, and returns one to give up waiting too.
func Waiting(reason string) Status { return Status{State: StateWaiting, Reason: reason} }

// Running returns the Status of a member that does its work.
func Running() Status { return Status{State: StateRunning} }

// String returns the state, with the reason or the error after it when there is one.
func (s Status) String() string {
	switch {
	case s.Err != nil:
		return fmt.Sprintf("%s: %v", s.State, s.Err)
	case s.Reason != "":
		return fmt.Sprintf("%s: %s", s.State, s.Reason)
	default:
		return string(s.State)
	}
}

// final reports whether the member has ended.
func (s Status) final() bool { return s.State == StateCompleted || s.State == StateFailed }

// MemberStatus is the Status of the member called Name. Members of different Groups may share a
// name.
type MemberStatus struct {
	Name   string
	Status Status
}

// Status returns the latest Status of every member whose Start was called, in start order: each
// Group followed by its own members, and those that have ended included. It may be called at any
// time, from an Observer too.
func (h *Host) Status() []MemberStatus {
	h.tree.mu.Lock()
	defer h.tree.mu.Unlock()
	var all []MemberStatus
	for _, s := range h.tree.statuses {
		all = append(all, *s)
	}
	return all
}

// reportKey is the context key under which an engine gives a member the function that takes the
// Status it reports, however the member is wrapped.
type reportKey struct{}

// reporterOf returns the function ctx carries, or one that does nothing for a Service started by
// itself.
func reporterOf(ctx context.Context) func(Status) {
	if report, ok := ctx.Value(reportKey{}).(func(Status)); ok {
		return report
	}
	return func(Status) {}
}

// track adds a member called name, starting, to the statuses.
func (t *tree) track(name string) *MemberStatus {
	t.mu.Lock()
	defer t.mu.Unlock()
	m := &MemberStatus{Name: name, Status: Status{State: StateStarting}}
	t.statuses = append(t.statuses, m)
	return m
}

// setStatus makes s the Status of m and gives the Observers an EventMemberStatus, unless m has ended
// or s says nothing new.
func (t *tree) setStatus(ctx context.Context, m *MemberStatus, s Status) {
	t.updateStatus(ctx, m, s, func(was Status) bool {
		return !was.final() && (was.State != s.State || was.Reason != s.Reason)
	})
}

// startReturned makes m running when it has reported nothing by the time its Start returned nil.
func (t *tree) startReturned(ctx context.Context, m *MemberStatus) {
	t.updateStatus(ctx, m, Running(), func(was Status) bool { return was.State == StateStarting })
}

// updateStatus makes s the Status of m, and tells the Observers, when applies says so of the one it
// has.
func (t *tree) updateStatus(ctx context.Context, m *MemberStatus, s Status, applies func(was Status) bool) {
	t.mu.Lock()
	changed := applies(m.Status)
	if changed {
		m.Status = s
	}
	t.mu.Unlock()
	if changed {
		t.observe(ctx, Event{Kind: EventMemberStatus, Member: m.Name, Status: s})
	}
}
