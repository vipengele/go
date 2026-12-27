package daemon

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
)

// eventLog is the ordered record of what a test observes across the update guard, the members and
// the ready callback, written from Run's goroutine and from each Start's.
type eventLog struct {
	mu     sync.Mutex
	events []string
}

func (e *eventLog) add(event string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.events = append(e.events, event)
}

func (e *eventLog) all() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.events)
}

// fakeGuard is an UpdateGuard driven by its test. Boot returns rolledBack and bootErr, Confirm
// returns confirmErr and UncountBoot uncountErr; each records itself in events when that is set. With holdConfirm, Confirm
// reports itself on confirmEntered and blocks until the test closes confirmRelease.
type fakeGuard struct {
	events     *eventLog
	rolledBack bool
	bootErr    error
	confirmErr error
	uncountErr error

	holdConfirm    bool
	confirmEntered chan struct{}
	confirmRelease chan struct{}

	boots    atomic.Int32
	confirms atomic.Int32
	uncounts atomic.Int32
}

func newFakeGuard(events *eventLog) *fakeGuard {
	return &fakeGuard{
		events:         events,
		confirmEntered: make(chan struct{}, 1),
		confirmRelease: make(chan struct{}),
	}
}

func (g *fakeGuard) Boot(context.Context) (bool, error) {
	g.boots.Add(1)
	if g.events != nil {
		g.events.add("boot")
	}
	return g.rolledBack, g.bootErr
}

func (g *fakeGuard) Confirm(context.Context) error {
	g.confirms.Add(1)
	if g.events != nil {
		g.events.add("confirm")
	}
	if g.holdConfirm {
		g.confirmEntered <- struct{}{}
		<-g.confirmRelease
	}
	return g.confirmErr
}

func (g *fakeGuard) UncountBoot(context.Context) error {
	g.uncounts.Add(1)
	if g.events != nil {
		g.events.add("uncount")
	}
	return g.uncountErr
}

// checkCount fails the test unless n holds want calls of what.
func checkCount(t *testing.T, what string, n *atomic.Int32, want int32) {
	t.Helper()
	if got := n.Load(); got != want {
		t.Errorf("%s called %d times, want %d", what, got, want)
	}
}

// guardRecords returns the records in log about the update guard.
func guardRecords(log *capturedLog) []logged {
	var out []logged
	for _, r := range log.all() {
		if r.msg == msgUpdateRollbackUnrecorded || r.msg == msgUpdateConfirmFailed || r.msg == msgUpdateBackupKept || r.msg == msgUpdateUncountFailed {
			out = append(out, r)
		}
	}
	return out
}

// checkGuardRecord fails the test unless records is one record at level with msg, no member and
// an err attribute wrapping want.
func checkGuardRecord(t *testing.T, records []logged, level slog.Level, msg string, want error) {
	t.Helper()
	if len(records) != 1 {
		t.Fatalf("update guard records = %v, want one %q", records, msg)
	}
	r := records[0]
	if r.level != level || r.msg != msg {
		t.Errorf("record = %v %q, want %v %q", r.level, r.msg, level, msg)
	}
	if v, ok := r.attrs["member"]; ok {
		t.Errorf("record %q: member = %v, want none", r.msg, v)
	}
	v, ok := r.attrs["err"]
	if !ok {
		t.Fatalf("record %q: no err attribute", r.msg)
	}
	if !errors.Is(errAttr(v), want) {
		t.Errorf("record %q: err = %v, want it to wrap %v", r.msg, v, want)
	}
}
