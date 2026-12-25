package health

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"go.vipengele.org/commons/clock"
	"go.vipengele.org/commons/clock/clocktest"
	"go.vipengele.org/commons/execctx"
	"go.vipengele.org/commons/securityctx"
)

func pass(context.Context) error { return nil }

// isClosed reports whether ch is closed, without blocking.
func isClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// awaitNoTimers yields until clock has no pending timer, and fails the test when a bounded number
// of yields does not get it there.
func awaitNoTimers(t *testing.T, clock *clocktest.Manual) {
	t.Helper()
	for range 1_000_000 {
		if clock.Pending() == 0 {
			return
		}
		runtime.Gosched()
	}
	t.Errorf("%d timers pending, want none", clock.Pending())
}

func failWith(msg string) Check {
	return func(context.Context) error { return errors.New(msg) }
}

func TestSnapshotOverallState(t *testing.T) {
	tests := []struct {
		name   string
		add    func(t *testing.T, h *Health)
		status State
		live   bool
		ready  bool
	}{
		{
			name:   "no checks",
			add:    func(*testing.T, *Health) {},
			status: StateOK, live: true, ready: true,
		},
		{
			name: "all pass",
			add: func(t *testing.T, h *Health) {
				mustAdd(t, h, "db", pass)
				mustAdd(t, h, "loop", pass, Liveness)
			},
			status: StateOK, live: true, ready: true,
		},
		{
			name: "readiness fails",
			add: func(t *testing.T, h *Health) {
				mustAdd(t, h, "db", failWith("refused"), Readiness)
				mustAdd(t, h, "loop", pass, Liveness)
			},
			status: StateUnready, live: true, ready: false,
		},
		{
			name: "liveness fails",
			add: func(t *testing.T, h *Health) {
				mustAdd(t, h, "db", pass)
				mustAdd(t, h, "loop", failWith("stuck"), Liveness)
			},
			status: StateDown, live: false, ready: false,
		},
		{
			name: "liveness and readiness fail",
			add: func(t *testing.T, h *Health) {
				mustAdd(t, h, "db", failWith("refused"))
				mustAdd(t, h, "loop", failWith("stuck"), Liveness)
			},
			status: StateDown, live: false, ready: false,
		},
		{
			name: "check of both kinds fails",
			add: func(t *testing.T, h *Health) {
				mustAdd(t, h, "supervisor", failWith("stopping"), Liveness, Readiness)
			},
			status: StateDown, live: false, ready: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := New()
			tt.add(t, h)
			snap := h.Snapshot(t.Context())
			if snap.Status != tt.status || snap.Live != tt.live || snap.Ready != tt.ready {
				t.Errorf("Snapshot = status %q, live %v, ready %v; want %q, %v, %v",
					snap.Status, snap.Live, snap.Ready, tt.status, tt.live, tt.ready)
			}
		})
	}
}

func mustAdd(t *testing.T, h *Health, name string, check Check, kinds ...Kind) {
	t.Helper()
	if err := h.Add(name, check, kinds...); err != nil {
		t.Fatalf("Add(%q) = %v", name, err)
	}
}

func TestSnapshotCheckResults(t *testing.T) {
	clock := clocktest.New(time.Date(2026, 11, 4, 3, 22, 0, 0, time.UTC))
	h := New(WithClock(clock))
	mustAdd(t, h, "zeta", pass)
	mustAdd(t, h, "alpha", failWith("refused"), Readiness, Liveness, Readiness)
	mustAdd(t, h, "mid", pass, Liveness)
	clock.Advance(90*time.Second + 500*time.Millisecond)

	snap := h.Snapshot(t.Context())

	if !snap.StartedAt.Equal(time.Date(2026, 11, 4, 3, 22, 0, 0, time.UTC)) {
		t.Errorf("StartedAt = %v, want the clock at New", snap.StartedAt)
	}
	if snap.Uptime != 90*time.Second+500*time.Millisecond {
		t.Errorf("Uptime = %v, want 1m30.5s", snap.Uptime)
	}
	want := []CheckResult{
		{Name: "alpha", Kinds: []Kind{Liveness, Readiness}, Status: CheckFail, Error: "refused"},
		{Name: "mid", Kinds: []Kind{Liveness}, Status: CheckPass},
		{Name: "zeta", Kinds: []Kind{Readiness}, Status: CheckPass},
	}
	if len(snap.Checks) != len(want) {
		t.Fatalf("Checks = %+v, want %+v", snap.Checks, want)
	}
	for i := range want {
		got := snap.Checks[i]
		if got.Name != want[i].Name || !slices.Equal(got.Kinds, want[i].Kinds) ||
			got.Status != want[i].Status || got.Error != want[i].Error || got.Duration != 0 {
			t.Errorf("Checks[%d] = %+v, want %+v", i, got, want[i])
		}
	}
}

func TestSnapshotTimeout(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })

	h := New(WithCheckTimeout(time.Millisecond))
	mustAdd(t, h, "ignores-context", func(context.Context) error {
		<-release
		return nil
	})
	mustAdd(t, h, "honours-context", func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	})

	snap := h.Snapshot(t.Context())

	if snap.Status != StateUnready {
		t.Errorf("Status = %q, want %q", snap.Status, StateUnready)
	}
	for _, r := range snap.Checks {
		if r.Status != CheckFail {
			t.Errorf("check %q: Status = %q, want %q", r.Name, r.Status, CheckFail)
		}
		if !strings.HasPrefix(r.Error, ErrCheckTimeout.Error()) {
			t.Errorf("check %q: Error = %q, want the timeout error", r.Name, r.Error)
		}
		if r.Duration < time.Millisecond {
			t.Errorf("check %q: Duration = %v, want at least the timeout", r.Name, r.Duration)
		}
	}
}

// blockingCheck returns a Check that signals entered once it runs and then waits for its context
// to end, returning the context's error.
func blockingCheck(entered chan<- struct{}) Check {
	return func(ctx context.Context) error {
		entered <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	}
}

// awaitIdle waits until the call in progress in s, if any, has returned.
func awaitIdle[T any](s *callState[T]) {
	s.mu.Lock()
	c := s.current
	s.mu.Unlock()
	if c != nil {
		<-c.returned
	}
}

// snapshotAsync takes a Snapshot of h under ctx in a goroutine of its own and delivers it on the
// returned channel.
func snapshotAsync(h *Health, ctx context.Context) <-chan Snapshot {
	snap := make(chan Snapshot, 1)
	go func() { snap <- h.Snapshot(ctx) }()
	return snap
}

func TestSnapshotTimeoutExpiresOnTheClock(t *testing.T) {
	clock := clocktest.New(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC))
	h := New(WithClock(clock), WithCheckTimeout(time.Minute))
	entered := make(chan struct{}, 1)
	mustAdd(t, h, "waits", blockingCheck(entered))

	snap := snapshotAsync(h, t.Context())
	<-entered
	clock.Advance(time.Minute - time.Nanosecond)
	select {
	case s := <-snap:
		t.Fatalf("Snapshot returned before the timeout: %+v", s)
	default:
	}
	clock.Advance(time.Nanosecond)

	got := (<-snap).Checks[0]
	want := fmt.Errorf("%w after %v", ErrCheckTimeout, time.Minute).Error()
	if got.Status != CheckFail || got.Error != want {
		t.Errorf("check = %+v, want a fail with %q", got, want)
	}
	if got.Duration != time.Minute {
		t.Errorf("Duration = %v, want the timeout on the clock", got.Duration)
	}
	awaitNoTimers(t, clock)
}

func TestSnapshotCallerCancelIsNotATimeout(t *testing.T) {
	clock := clocktest.New(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC))
	h := New(WithClock(clock), WithCheckTimeout(time.Minute))
	entered := make(chan struct{}, 1)
	mustAdd(t, h, "waits", blockingCheck(entered))
	ctx, cancel := context.WithCancel(t.Context())

	snap := snapshotAsync(h, ctx)
	<-entered
	cancel()

	got := (<-snap).Checks[0]
	if got.Status != CheckFail || got.Error != context.Canceled.Error() {
		t.Errorf("check = %+v, want a fail with %q", got, context.Canceled)
	}
	clock.Advance(time.Minute)
	awaitNoTimers(t, clock)
}

func TestSnapshotCallerDeadlineIsNotATimeout(t *testing.T) {
	clock := clocktest.New(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC))
	h := New(WithClock(clock), WithCheckTimeout(time.Minute))
	entered := make(chan struct{}, 1)
	mustAdd(t, h, "waits", blockingCheck(entered))
	ctx, cancel := withDeadline(clock, t.Context(), time.Second)
	defer cancel()

	snap := snapshotAsync(h, ctx)
	<-entered
	clock.Advance(time.Second)

	got := (<-snap).Checks[0]
	if got.Status != CheckFail || got.Error != context.DeadlineExceeded.Error() {
		t.Errorf("check = %+v, want a fail with %q", got, context.DeadlineExceeded)
	}
}

// startedRun returns a Health whose one check has been started by a Snapshot under a context that
// has since been cancelled. The check returns nil once release is closed and ignores its context;
// calls counts how often it ran.
func startedRun(t *testing.T) (h *Health, release chan struct{}, calls *atomic.Int32) {
	t.Helper()
	entered := make(chan struct{}, 1)
	release, calls = make(chan struct{}), &atomic.Int32{}
	h = New(WithCheckTimeout(time.Minute))
	mustAdd(t, h, "slow", func(context.Context) error {
		calls.Add(1)
		entered <- struct{}{}
		<-release
		return nil
	})
	ctx, cancel := context.WithCancel(t.Context())
	dropped := snapshotAsync(h, ctx)
	<-entered
	cancel()
	if got := (<-dropped).Checks[0]; got.Status != CheckFail || got.Error != context.Canceled.Error() {
		t.Fatalf("check of the cancelled caller = %+v, want a fail with %q", got, context.Canceled)
	}
	return h, release, calls
}

func TestSnapshotSharesTheRunACancelledCallerStarted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, release, calls := startedRun(t)

		first, second := snapshotAsync(h, t.Context()), snapshotAsync(h, t.Context())
		synctest.Wait()
		close(release)

		for _, snap := range []Snapshot{<-first, <-second} {
			if got := snap.Checks[0]; got.Status != CheckPass {
				t.Errorf("check = %+v, want a pass: only another caller went away", got)
			}
		}
		if got := calls.Load(); got != 1 {
			t.Errorf("check called %d times, want the one run shared", got)
		}
	})
}

func TestSnapshotRunOfACancelledCallerIsBlockedOnlyPastItsTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, release, calls := startedRun(t)
		defer close(release)

		time.Sleep(time.Minute)
		synctest.Wait()

		got := h.Snapshot(t.Context()).Checks[0]
		if got.Status != CheckFail || !strings.Contains(got.Error, "still running") || got.Duration != 0 {
			t.Errorf("check = %+v, want an immediate fail naming the run still running", got)
		}
		if got := calls.Load(); got != 1 {
			t.Errorf("check called %d times, want 1", got)
		}
	})
}

func TestSnapshotUpdateReporterOutlivesACancelledCaller(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		h := New(WithUpdateReporter(func(ctx context.Context) UpdateStatus {
			<-release
			if ctx.Err() != nil {
				return UpdateStatus{State: UpdateUnknown, Error: ctx.Err().Error()}
			}
			return UpdateStatus{State: UpdateIdle}
		}))
		ctx, cancel := context.WithCancel(t.Context())
		dropped := snapshotAsync(h, ctx)
		synctest.Wait()
		cancel()
		<-dropped

		snap := snapshotAsync(h, t.Context())
		synctest.Wait()
		close(release)

		if got := (<-snap).Update; got.State != UpdateIdle {
			t.Errorf("Update = %+v, want idle", got)
		}
	})
}

func TestWithClock(t *testing.T) {
	manual := clocktest.New(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC))
	tests := []struct {
		name string
		opts []Option
		want clock.Clock
	}{
		{name: "default", want: clock.System()},
		{name: "nil is the system clock", opts: []Option{WithClock(nil)}, want: clock.System()},
		{name: "a clock", opts: []Option{WithClock(manual)}, want: manual},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := New(tt.opts...).clock; got != tt.want {
				t.Errorf("clock = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestSnapshotDoesNotRerunCheckWithAbandonedRun(t *testing.T) {
	release, returned := make(chan struct{}), make(chan struct{}, 1)
	var calls atomic.Int32
	h := New(WithCheckTimeout(time.Millisecond))
	mustAdd(t, h, "stuck", func(context.Context) error {
		defer func() { returned <- struct{}{} }()
		if calls.Add(1) == 1 {
			<-release
		}
		return nil
	})
	state := h.checks["stuck"].state

	first := h.Snapshot(t.Context()).Checks[0]
	if first.Status != CheckFail || !strings.HasPrefix(first.Error, ErrCheckTimeout.Error()) {
		t.Fatalf("first run = %+v, want a fail with the timeout", first)
	}

	second := h.Snapshot(t.Context()).Checks[0]
	if second.Status != CheckFail || !strings.Contains(second.Error, "still running") {
		t.Errorf("run during the abandoned one = %+v, want a fail naming the run still running", second)
	}
	if !strings.HasPrefix(second.Error, ErrCheckTimeout.Error()) {
		t.Errorf("run during the abandoned one: Error = %q, want the timeout error", second.Error)
	}
	if second.Duration != 0 {
		t.Errorf("run during the abandoned one: Duration = %v, want 0 for a check never called", second.Duration)
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("check called %d times while its abandoned run was still running, want 1", got)
	}

	close(release)
	<-returned
	awaitIdle(state)

	third := h.Snapshot(t.Context()).Checks[0]
	if third.Status != CheckPass {
		t.Errorf("run after the abandoned one returned = %+v, want a pass", third)
	}
	if got := calls.Load(); got != 2 {
		t.Errorf("check called %d times, want 2", got)
	}
}

func TestSnapshotCancelledContext(t *testing.T) {
	h := New()
	mustAdd(t, h, "waits", func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	snap := h.Snapshot(ctx)

	if got := snap.Checks[0]; got.Status != CheckFail || got.Error != context.Canceled.Error() {
		t.Errorf("check = %+v, want a fail with %q", got, context.Canceled)
	}
}

func TestSnapshotPanic(t *testing.T) {
	h := New()
	mustAdd(t, h, "boom", func(context.Context) error { panic("kaboom") }, Liveness)
	mustAdd(t, h, "fine", pass)

	snap := h.Snapshot(t.Context())

	if snap.Status != StateDown {
		t.Errorf("Status = %q, want %q", snap.Status, StateDown)
	}
	got := snap.Checks[0]
	if got.Status != CheckFail || !strings.Contains(got.Error, "panicked: kaboom") {
		t.Errorf("check = %+v, want a fail naming the panic", got)
	}
	if snap.Checks[1].Status != CheckPass {
		t.Errorf("check %q = %q, want %q", snap.Checks[1].Name, snap.Checks[1].Status, CheckPass)
	}
}

func TestSnapshotRunsChecksConcurrently(t *testing.T) {
	// Each check returns only once the other has started, so running them in turn deadlocks.
	a, b := make(chan struct{}), make(chan struct{})
	h := New()
	mustAdd(t, h, "a", func(context.Context) error {
		close(a)
		<-b
		return nil
	})
	mustAdd(t, h, "b", func(context.Context) error {
		close(b)
		<-a
		return nil
	})

	if snap := h.Snapshot(t.Context()); snap.Status != StateOK {
		t.Errorf("Snapshot = %+v, want both checks to pass", snap)
	}
}

func TestAddRejects(t *testing.T) {
	tests := []struct {
		name      string
		checkName string
		check     Check
		kinds     []Kind
		want      error
	}{
		{name: "empty name", checkName: "", check: pass, want: ErrBlankCheckName},
		{name: "blank name", checkName: " \t", check: pass, want: ErrBlankCheckName},
		{name: "duplicate name", checkName: "taken", check: pass, want: ErrDuplicateCheck},
		{name: "nil check", checkName: "new", check: nil, want: ErrNilCheck},
		{name: "zero kind", checkName: "new", check: pass, kinds: []Kind{0}, want: ErrUnknownKind},
		{name: "unknown kind", checkName: "new", check: pass, kinds: []Kind{Readiness, 7}, want: ErrUnknownKind},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := New()
			mustAdd(t, h, "taken", pass)

			if err := h.Add(tt.checkName, tt.check, tt.kinds...); !errors.Is(err, tt.want) {
				t.Errorf("Add = %v, want %v", err, tt.want)
			}
			if snap := h.Snapshot(t.Context()); len(snap.Checks) != 1 {
				t.Errorf("Checks = %+v, want only the check added before", snap.Checks)
			}
		})
	}
}

func TestAddAllRegistersNoneWhenOneIsRejected(t *testing.T) {
	tests := []struct {
		name   string
		checks []NamedCheck
		want   error
	}{
		{
			name:   "name already held",
			checks: []NamedCheck{{Name: "first", Check: pass}, {Name: "taken", Check: pass}},
			want:   ErrDuplicateCheck,
		},
		{
			name:   "name given twice",
			checks: []NamedCheck{{Name: "twice", Check: pass}, {Name: "twice", Check: pass}},
			want:   ErrDuplicateCheck,
		},
		{
			name:   "blank name",
			checks: []NamedCheck{{Name: "first", Check: pass}, {Name: " ", Check: pass}},
			want:   ErrBlankCheckName,
		},
		{
			name:   "nil check",
			checks: []NamedCheck{{Name: "first", Check: pass}, {Name: "second"}},
			want:   ErrNilCheck,
		},
		{
			name:   "unknown kind",
			checks: []NamedCheck{{Name: "first", Check: pass}, {Name: "second", Check: pass, Kinds: []Kind{Liveness, 7}}},
			want:   ErrUnknownKind,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := New()
			mustAdd(t, h, "taken", pass)

			if err := h.AddAll(tt.checks...); !errors.Is(err, tt.want) {
				t.Fatalf("AddAll = %v, want %v", err, tt.want)
			}
			if snap := h.Snapshot(t.Context()); len(snap.Checks) != 1 || snap.Checks[0].Name != "taken" {
				t.Errorf("Checks = %+v, want only the check added before", snap.Checks)
			}
		})
	}
}

func TestAddAllRegistersEveryCheck(t *testing.T) {
	h := New()
	if err := h.AddAll(
		NamedCheck{Name: "supervisor", Check: pass, Kinds: []Kind{Readiness, Liveness}},
		NamedCheck{Name: "db", Check: pass},
	); err != nil {
		t.Fatalf("AddAll = %v", err)
	}

	snap := h.Snapshot(t.Context())

	want := []CheckResult{
		{Name: "db", Kinds: []Kind{Readiness}, Status: CheckPass},
		{Name: "supervisor", Kinds: []Kind{Liveness, Readiness}, Status: CheckPass},
	}
	if len(snap.Checks) != len(want) {
		t.Fatalf("Checks = %+v, want %+v", snap.Checks, want)
	}
	for i := range want {
		if got := snap.Checks[i]; got.Name != want[i].Name || !slices.Equal(got.Kinds, want[i].Kinds) {
			t.Errorf("Checks[%d] = %+v, want %+v", i, got, want[i])
		}
	}
}

func TestSnapshotOfRunsOnlyTheChecksOfItsKinds(t *testing.T) {
	tests := []struct {
		name      string
		kinds     []Kind
		want      []string
		status    State
		live      bool
		ready     bool
		notCalled []string
	}{
		{
			name:   "liveness",
			kinds:  []Kind{Liveness},
			want:   []string{"both", "loop"},
			status: StateOK, live: true, ready: true,
			notCalled: []string{"db"},
		},
		{
			name:   "readiness",
			kinds:  []Kind{Readiness},
			want:   []string{"both", "db"},
			status: StateUnready, live: true, ready: false,
			notCalled: []string{"loop"},
		},
		{
			name:   "no kinds is every check",
			want:   []string{"both", "db", "loop"},
			status: StateUnready, live: true, ready: false,
		},
		{
			name:   "both kinds is every check",
			kinds:  []Kind{Readiness, Liveness},
			want:   []string{"both", "db", "loop"},
			status: StateUnready, live: true, ready: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var mu sync.Mutex
			called := map[string]bool{}
			record := func(name string, err error) Check {
				return func(context.Context) error {
					mu.Lock()
					defer mu.Unlock()
					called[name] = true
					return err
				}
			}
			h := New()
			mustAdd(t, h, "loop", record("loop", nil), Liveness)
			mustAdd(t, h, "db", record("db", errors.New("refused")), Readiness)
			mustAdd(t, h, "both", record("both", nil), Liveness, Readiness)

			snap := h.SnapshotOf(t.Context(), tt.kinds...)

			var got []string
			for _, r := range snap.Checks {
				got = append(got, r.Name)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("Checks = %v, want %v", got, tt.want)
			}
			if snap.Status != tt.status || snap.Live != tt.live || snap.Ready != tt.ready {
				t.Errorf("SnapshotOf = status %q, live %v, ready %v; want %q, %v, %v",
					snap.Status, snap.Live, snap.Ready, tt.status, tt.live, tt.ready)
			}
			for _, name := range tt.notCalled {
				if called[name] {
					t.Errorf("check %q ran, want it left out of the snapshot", name)
				}
			}
		})
	}
}

func TestSnapshotOfNeverCallsTheUpdateReporter(t *testing.T) {
	var calls atomic.Int32
	h := New(WithUpdateReporter(func(context.Context) UpdateStatus {
		calls.Add(1)
		return UpdateStatus{State: UpdateIdle}
	}))
	mustAdd(t, h, "loop", pass, Liveness)

	for _, kinds := range [][]Kind{nil, {Liveness}, {Readiness}} {
		if snap := h.SnapshotOf(t.Context(), kinds...); snap.Update != nil {
			t.Errorf("SnapshotOf(%v).Update = %+v, want nil", kinds, snap.Update)
		}
	}
	if got := calls.Load(); got != 0 {
		t.Errorf("reporter called %d times, want 0", got)
	}
}

func TestAddAndSnapshotConcurrently(t *testing.T) {
	h := New()
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			if err := h.Add(fmt.Sprintf("check-%d", i), pass); err != nil {
				t.Errorf("Add = %v", err)
			}
		})
		wg.Go(func() { h.Snapshot(t.Context()) })
	}
	wg.Wait()

	if snap := h.Snapshot(t.Context()); len(snap.Checks) != 8 {
		t.Errorf("Checks = %d, want 8", len(snap.Checks))
	}
}

func TestWithCheckTimeout(t *testing.T) {
	tests := []struct {
		name    string
		timeout time.Duration
		want    time.Duration
	}{
		{name: "positive", timeout: time.Minute, want: time.Minute},
		{name: "zero keeps the default", timeout: 0, want: defaultCheckTimeout},
		{name: "negative keeps the default", timeout: -time.Second, want: defaultCheckTimeout},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := New(WithCheckTimeout(tt.timeout)).timeout; got != tt.want {
				t.Errorf("timeout = %v, want %v", got, tt.want)
			}
		})
	}
}

// fixedSnapshot is a Snapshot whose JSON form snapshotJSONBytes pins.
func fixedSnapshot() Snapshot {
	return Snapshot{
		Status:    StateUnready,
		Live:      true,
		Ready:     false,
		StartedAt: time.Date(2026, 11, 4, 4, 22, 7, 900_000_000, time.FixedZone("CET", 3600)),
		Uptime:    3*time.Minute + 59*time.Second + 999*time.Millisecond,
		Checks: []CheckResult{
			{Name: "db", Kinds: []Kind{Readiness}, Status: CheckFail, Error: "connection refused", Duration: 12*time.Millisecond + 999*time.Microsecond},
			{Name: "supervisor", Kinds: []Kind{Liveness, Readiness}, Status: CheckPass, Duration: 400 * time.Microsecond},
		},
	}
}

const snapshotJSONBytes = `{"status":"unready","live":true,"ready":false,"started_at":"2026-11-04T03:22:07Z",` +
	`"uptime_seconds":239,"checks":[` +
	`{"name":"db","kinds":["readiness"],"status":"fail","error":"connection refused","duration_ms":12},` +
	`{"name":"supervisor","kinds":["liveness","readiness"],"status":"pass","duration_ms":0}]}`

func TestSnapshotMarshalJSON(t *testing.T) {
	got, err := json.Marshal(fixedSnapshot())
	if err != nil {
		t.Fatalf("Marshal = %v", err)
	}
	if string(got) != snapshotJSONBytes {
		t.Errorf("Marshal =\n%s\nwant\n%s", got, snapshotJSONBytes)
	}
}

func TestSnapshotMarshalJSONEmptyChecks(t *testing.T) {
	got, err := json.Marshal(Snapshot{Status: StateOK, Live: true, Ready: true, StartedAt: time.Unix(0, 0)})
	if err != nil {
		t.Fatalf("Marshal = %v", err)
	}
	const want = `{"status":"ok","live":true,"ready":true,"started_at":"1970-01-01T00:00:00Z","uptime_seconds":0,"checks":[]}`
	if string(got) != want {
		t.Errorf("Marshal = %s, want %s", got, want)
	}
}

func TestCheckResultMarshalJSONRejectsUnknownKind(t *testing.T) {
	if _, err := json.Marshal(CheckResult{Name: "x", Kinds: []Kind{9}}); !errors.Is(err, ErrUnknownKind) {
		t.Errorf("Marshal = %v, want %v", err, ErrUnknownKind)
	}
}

func TestSnapshotJSONRoundTrip(t *testing.T) {
	// The body of /status is the snapshot inside an envelope that carries schema first.
	body := `{"schema":1,` + strings.TrimPrefix(snapshotJSONBytes, "{")

	var got Snapshot
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("Unmarshal = %v", err)
	}

	want := fixedSnapshot()
	if got.Status != want.Status || got.Live != want.Live || got.Ready != want.Ready {
		t.Errorf("Unmarshal = status %q, live %v, ready %v; want %q, %v, %v",
			got.Status, got.Live, got.Ready, want.Status, want.Live, want.Ready)
	}
	if !got.StartedAt.Equal(want.StartedAt.Truncate(time.Second)) {
		t.Errorf("StartedAt = %v, want %v to the second", got.StartedAt, want.StartedAt)
	}
	if got.Uptime != want.Uptime.Truncate(time.Second) {
		t.Errorf("Uptime = %v, want %v to the second", got.Uptime, want.Uptime)
	}
	if len(got.Checks) != len(want.Checks) {
		t.Fatalf("Checks = %+v, want %+v", got.Checks, want.Checks)
	}
	for i, w := range want.Checks {
		g := got.Checks[i]
		if g.Name != w.Name || !slices.Equal(g.Kinds, w.Kinds) || g.Status != w.Status ||
			g.Error != w.Error || g.Duration != w.Duration.Truncate(time.Millisecond) {
			t.Errorf("Checks[%d] = %+v, want %+v to the millisecond", i, g, w)
		}
	}

	again, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("Marshal = %v", err)
	}
	if string(again) != snapshotJSONBytes {
		t.Errorf("Marshal after Unmarshal =\n%s\nwant\n%s", again, snapshotJSONBytes)
	}
}

func TestSnapshotUnmarshalJSONRejects(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{name: "bad started_at", body: `{"started_at":"yesterday"}`},
		{name: "unknown kind", body: `{"started_at":"2026-11-04T03:22:07Z","checks":[{"kinds":["startup"]}]}`},
		{name: "not an object", body: `[]`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var s Snapshot
			if err := json.Unmarshal([]byte(tt.body), &s); err == nil {
				t.Errorf("Unmarshal succeeded, want an error")
			}
		})
	}
}

func TestKindString(t *testing.T) {
	for k, want := range map[Kind]string{Liveness: "liveness", Readiness: "readiness", 0: "Kind(0)"} {
		if got := k.String(); got != want {
			t.Errorf("Kind(%d).String() = %q, want %q", uint8(k), got, want)
		}
	}
}

func TestCheckResultMarshalJSONNilKindsIsAnEmptyArray(t *testing.T) {
	got, err := json.Marshal(CheckResult{Name: "x", Status: CheckPass})
	if err != nil {
		t.Fatalf("Marshal = %v", err)
	}
	const want = `{"name":"x","kinds":[],"status":"pass","duration_ms":0}`
	if string(got) != want {
		t.Errorf("Marshal = %s, want %s", got, want)
	}
}

func TestSnapshotFailsWithTheCauseOfTheCallersEnd(t *testing.T) {
	h := New()
	mustAdd(t, h, "waits", blockingCheck(make(chan struct{}, 1)))
	cause := errors.New("caller cause")
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(cause)

	if got := h.Snapshot(ctx).Checks[0]; got.Status != CheckFail || got.Error != cause.Error() {
		t.Errorf("check = %+v, want a fail with %q", got, cause)
	}
}

func TestJoinCallThatGivesUpOnItsContextFailsWithTheTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := New(WithCheckTimeout(time.Minute))
		state := &callState[struct{}]{}

		c := state.join(h, t.Context(), func() string { return "check" },
			func(ctx context.Context) (struct{}, error) {
				<-ctx.Done()
				return struct{}{}, ctx.Err()
			})
		<-c.returned

		want := fmt.Errorf("%w after %v", ErrCheckTimeout, time.Minute).Error()
		if !errors.Is(c.err, ErrCheckTimeout) || c.err.Error() != want {
			t.Errorf("err = %v, want %q, not the context's own error", c.err, want)
		}
	})
}

func TestSnapshotRunCarriesNoSecurityContext(t *testing.T) {
	h := New()
	mustAdd(t, h, "who", func(ctx context.Context) error {
		if s, ok := securityctx.From(ctx); ok {
			return fmt.Errorf("runs as %v", s.Principal())
		}
		return nil
	})
	err := execctx.Execute(t.Context(), func(ctx context.Context) error {
		ctx, err := securityctx.Establish(ctx, securityctx.User("alice"))
		if err != nil {
			return err
		}
		if got := h.Snapshot(ctx).Checks[0]; got.Status != CheckPass {
			t.Errorf("check = %+v, want no security context in a run other callers share", got)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSnapshotCheckThatExitsItsGoroutineFails(t *testing.T) {
	h := New()
	mustAdd(t, h, "exits", func(context.Context) error {
		runtime.Goexit()
		return nil
	})

	if got := h.Snapshot(t.Context()).Checks[0]; got.Status != CheckFail || !strings.Contains(got.Error, "exited without returning") {
		t.Errorf("check = %+v, want a fail naming the exit", got)
	}
}

// fixedUpdate is an UpdateStatus with every field set, whose JSON form updateJSONBytes pins.
func fixedUpdate() UpdateStatus {
	return UpdateStatus{
		State:        UpdatePending,
		FromVersion:  "v1.4.0",
		ToVersion:    "v1.5.0",
		BootAttempts: 2,
		Reason:       "awaiting confirmation",
		StartedAt:    time.Date(2026, 11, 4, 3, 20, 0, 0, time.UTC),
		UpdatedAt:    time.Date(2026, 11, 4, 3, 21, 30, 0, time.UTC),
		Channel:      "stable",
		Watermark:    "v1.5.0",
		Error:        "first boot exited 1",
	}
}

const updateJSONBytes = `{"status":"pending","from_version":"v1.4.0","to_version":"v1.5.0","boot_attempts":2,` +
	`"reason":"awaiting confirmation","started_at":"2026-11-04T03:20:00Z","updated_at":"2026-11-04T03:21:30Z",` +
	`"channel":"stable","watermark":"v1.5.0","error":"first boot exited 1"}`

func TestUpdateStatusMarshalJSON(t *testing.T) {
	tests := []struct {
		name   string
		status UpdateStatus
		want   string
	}{
		{name: "every field", status: fixedUpdate(), want: updateJSONBytes},
		{name: "idle is spelled out", status: UpdateStatus{State: UpdateIdle}, want: `{"status":"idle"}`},
		{name: "rolled back", status: UpdateStatus{State: UpdateRolledBack}, want: `{"status":"rolled_back"}`},
		{name: "empty state is unknown", status: UpdateStatus{}, want: `{"status":"unknown"}`},
		{name: "unrecognised state is unknown", status: UpdateStatus{State: "rebooting"}, want: `{"status":"unknown"}`},
		{
			name:   "times are UTC to the second",
			status: UpdateStatus{State: UpdateConfirmed, UpdatedAt: time.Date(2026, 11, 4, 4, 21, 30, 900_000_000, time.FixedZone("CET", 3600))},
			want:   `{"status":"confirmed","updated_at":"2026-11-04T03:21:30Z"}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := json.Marshal(tt.status)
			if err != nil {
				t.Fatalf("Marshal = %v", err)
			}
			if string(got) != tt.want {
				t.Errorf("Marshal =\n%s\nwant\n%s", got, tt.want)
			}
		})
	}
}

func TestUpdateStatusJSONRoundTrip(t *testing.T) {
	var got UpdateStatus
	if err := json.Unmarshal([]byte(updateJSONBytes), &got); err != nil {
		t.Fatalf("Unmarshal = %v", err)
	}
	if got != fixedUpdate() {
		t.Errorf("Unmarshal = %+v, want %+v", got, fixedUpdate())
	}
	again, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("Marshal = %v", err)
	}
	if string(again) != updateJSONBytes {
		t.Errorf("Marshal after Unmarshal =\n%s\nwant\n%s", again, updateJSONBytes)
	}
}

func TestUpdateStatusUnmarshalJSONStateIsNeverIdleByDefault(t *testing.T) {
	tests := []struct {
		name string
		body string
		want UpdateState
	}{
		{name: "idle", body: `{"status":"idle"}`, want: UpdateIdle},
		{name: "missing status", body: `{}`, want: UpdateUnknown},
		{name: "empty status", body: `{"status":""}`, want: UpdateUnknown},
		{name: "unrecognised status", body: `{"status":"rebooting"}`, want: UpdateUnknown},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got UpdateStatus
			if err := json.Unmarshal([]byte(tt.body), &got); err != nil {
				t.Fatalf("Unmarshal = %v", err)
			}
			if got.State != tt.want {
				t.Errorf("State = %q, want %q", got.State, tt.want)
			}
		})
	}
}

func TestUpdateStatusUnmarshalJSONRejects(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{name: "bad started_at", body: `{"status":"pending","started_at":"yesterday"}`},
		{name: "bad updated_at", body: `{"status":"pending","updated_at":"today"}`},
		{name: "not an object", body: `[]`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var u UpdateStatus
			if err := json.Unmarshal([]byte(tt.body), &u); err == nil {
				t.Errorf("Unmarshal succeeded, want an error")
			}
		})
	}
}

func TestSnapshotWithUpdateJSONRoundTrip(t *testing.T) {
	snap := fixedSnapshot()
	update := fixedUpdate()
	snap.Update = &update
	want := strings.TrimSuffix(snapshotJSONBytes, "}") + `,"update":` + updateJSONBytes + `}`

	got, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("Marshal = %v", err)
	}
	if string(got) != want {
		t.Fatalf("Marshal =\n%s\nwant\n%s", got, want)
	}

	var back Snapshot
	if err := json.Unmarshal([]byte(`{"schema":1,`+strings.TrimPrefix(want, "{")), &back); err != nil {
		t.Fatalf("Unmarshal = %v", err)
	}
	if back.Update == nil || *back.Update != update {
		t.Errorf("Update = %+v, want %+v", back.Update, update)
	}
	again, err := json.Marshal(back)
	if err != nil {
		t.Fatalf("Marshal = %v", err)
	}
	if string(again) != want {
		t.Errorf("Marshal after Unmarshal =\n%s\nwant\n%s", again, want)
	}
}

func TestSnapshotWithoutUpdateDecodesToNil(t *testing.T) {
	var got Snapshot
	if err := json.Unmarshal([]byte(snapshotJSONBytes), &got); err != nil {
		t.Fatalf("Unmarshal = %v", err)
	}
	if got.Update != nil {
		t.Errorf("Update = %+v, want nil", got.Update)
	}
}

func TestSnapshotUpdateAbsentWithoutReporter(t *testing.T) {
	for name, opts := range map[string][]Option{
		"no option":  nil,
		"nil option": {WithUpdateReporter(nil)},
	} {
		t.Run(name, func(t *testing.T) {
			snap := New(opts...).Snapshot(t.Context())
			if snap.Update != nil {
				t.Errorf("Update = %+v, want nil", snap.Update)
			}
			got, err := json.Marshal(snap)
			if err != nil {
				t.Fatalf("Marshal = %v", err)
			}
			if strings.Contains(string(got), `"update"`) {
				t.Errorf("Marshal = %s, want no update key", got)
			}
		})
	}
}

func TestSnapshotCarriesTheReportedUpdate(t *testing.T) {
	h := New(WithUpdateReporter(func(context.Context) UpdateStatus { return fixedUpdate() }))

	snap := h.Snapshot(t.Context())

	if snap.Update == nil || *snap.Update != fixedUpdate() {
		t.Errorf("Update = %+v, want %+v", snap.Update, fixedUpdate())
	}
}

func TestSnapshotReportedEmptyStateIsUnknown(t *testing.T) {
	h := New(WithUpdateReporter(func(context.Context) UpdateStatus {
		return UpdateStatus{Reason: "no record"}
	}))

	got := h.Snapshot(t.Context()).Update

	if got == nil || got.State != UpdateUnknown || got.Reason != "no record" {
		t.Errorf("Update = %+v, want unknown with the reporter's reason", got)
	}
}

func TestSnapshotUpdateNeverChangesTheOverallState(t *testing.T) {
	states := []UpdateState{UpdateIdle, UpdatePending, UpdateConfirmed, UpdateRolledBack, UpdateUnknown, ""}
	for _, readyErr := range []string{"", "refused"} {
		for _, state := range states {
			t.Run(fmt.Sprintf("%q with readiness error %q", state, readyErr), func(t *testing.T) {
				h := New(WithUpdateReporter(func(context.Context) UpdateStatus {
					return UpdateStatus{State: state, Error: "update failed"}
				}))
				ready := Check(pass)
				wantStatus, wantReady := StateOK, true
				if readyErr != "" {
					ready = failWith(readyErr)
					wantStatus, wantReady = StateUnready, false
				}
				mustAdd(t, h, "db", ready)
				mustAdd(t, h, "loop", pass, Liveness)

				snap := h.Snapshot(t.Context())

				if snap.Status != wantStatus || !snap.Live || snap.Ready != wantReady {
					t.Errorf("Snapshot = status %q, live %v, ready %v; want %q, true, %v",
						snap.Status, snap.Live, snap.Ready, wantStatus, wantReady)
				}
			})
		}
	}
}

func TestSnapshotUpdateReporterTimeout(t *testing.T) {
	clock := clocktest.New(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC))
	entered, release, returned := make(chan struct{}, 1), make(chan struct{}), make(chan struct{}, 1)
	var calls atomic.Int32
	h := New(WithClock(clock), WithCheckTimeout(time.Minute),
		WithUpdateReporter(func(context.Context) UpdateStatus {
			defer func() { returned <- struct{}{} }()
			if calls.Add(1) == 1 {
				entered <- struct{}{}
				<-release
			}
			return UpdateStatus{State: UpdateIdle}
		}))

	snap := snapshotAsync(h, t.Context())
	<-entered
	clock.Advance(time.Minute - time.Nanosecond)
	select {
	case s := <-snap:
		t.Fatalf("Snapshot returned before the timeout: %+v", s)
	default:
	}
	clock.Advance(time.Nanosecond)

	first := <-snap
	want := fmt.Errorf("%w after %v", ErrCheckTimeout, time.Minute).Error()
	if first.Update == nil || first.Update.State != UpdateUnknown || first.Update.Error != want {
		t.Fatalf("Update = %+v, want unknown with %q", first.Update, want)
	}
	if first.Status != StateOK {
		t.Errorf("Status = %q, want %q: the update never changes it", first.Status, StateOK)
	}
	awaitNoTimers(t, clock)

	second := h.Snapshot(t.Context()).Update
	if second == nil || second.State != UpdateUnknown || !strings.Contains(second.Error, "still running") {
		t.Errorf("Update during the abandoned call = %+v, want unknown naming the call still running", second)
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("reporter called %d times while its abandoned call was still running, want 1", got)
	}

	close(release)
	<-returned
	awaitIdle(h.reporterState)

	third := h.Snapshot(t.Context()).Update
	if third == nil || third.State != UpdateIdle {
		t.Errorf("Update after the abandoned call returned = %+v, want idle", third)
	}
	if got := calls.Load(); got != 2 {
		t.Errorf("reporter called %d times, want 2", got)
	}
}

func TestSnapshotUpdateReporterGetsTheCheckDeadline(t *testing.T) {
	clock := clocktest.New(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC))
	h := New(WithClock(clock), WithCheckTimeout(time.Minute),
		WithUpdateReporter(func(ctx context.Context) UpdateStatus {
			deadline, ok := ctx.Deadline()
			if !ok || !deadline.Equal(clock.Now().Add(time.Minute)) {
				return UpdateStatus{State: UpdateUnknown, Error: fmt.Sprintf("deadline %v, %v", deadline, ok)}
			}
			return UpdateStatus{State: UpdateConfirmed}
		}))

	if got := h.Snapshot(t.Context()).Update; got == nil || got.State != UpdateConfirmed {
		t.Errorf("Update = %+v, want the reporter to see the check timeout as its deadline", got)
	}
}

func TestSnapshotUpdateReporterPanic(t *testing.T) {
	h := New(WithUpdateReporter(func(context.Context) UpdateStatus { panic("kaboom") }))
	mustAdd(t, h, "db", pass)

	snap := h.Snapshot(t.Context())

	if snap.Status != StateOK {
		t.Errorf("Status = %q, want %q", snap.Status, StateOK)
	}
	got := snap.Update
	if got == nil || got.State != UpdateUnknown || !strings.Contains(got.Error, "update reporter panicked: kaboom") {
		t.Errorf("Update = %+v, want unknown naming the panic", got)
	}
}
