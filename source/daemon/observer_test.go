package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.vipengele.org/commons/clock/clocktest"
	"go.vipengele.org/commons/logging"
)

// observed is the ordered record of the Events an Observer received. Its lock keeps a reader in
// the test goroutine safe while Run still runs, and Observe safe from any goroutine.
type observed struct {
	mu     sync.Mutex
	events []Event
}

func (o *observed) Observe(_ context.Context, e Event) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.events = append(o.events, e)
}

func (o *observed) all() []Event {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.events)
}

// kinds returns each event as "<kind> <runner>", or "<kind>" when it names no Runner.
func kinds(events []Event) []string {
	out := make([]string, len(events))
	for i, e := range events {
		out[i] = string(e.Kind)
		if e.Runner != "" {
			out[i] += " " + e.Runner
		}
	}
	return out
}

// ofRunner returns the events of the Runner called name.
func ofRunner(events []Event, name string) []Event {
	var out []Event
	for _, e := range events {
		if e.Runner == name {
			out = append(out, e)
		}
	}
	return out
}

// eventOf returns the one event of kind in events, failing the test when there is not exactly one.
func eventOf(t *testing.T, events []Event, kind EventKind) Event {
	t.Helper()
	var found []Event
	for _, e := range events {
		if e.Kind == kind {
			found = append(found, e)
		}
	}
	if len(found) != 1 {
		t.Fatalf("events of kind %q = %v, want one", kind, found)
	}
	return found[0]
}

// panickingObserver panics on every event.
type panickingObserver struct{}

func (panickingObserver) Observe(context.Context, Event) { panic("observer boom") }

func TestNewRejectsANilObserver(t *testing.T) {
	s, err := New([]Runner{&fakeRunner{name: "a"}}, WithObserver(nil))
	if err == nil {
		t.Fatal("New with a nil observer succeeded")
	}
	if s != nil {
		t.Error("New returned a Supervisor alongside an error")
	}
}

func TestUpdateGuardIsUnwrappedWithoutAnObserver(t *testing.T) {
	g := newFakeGuard(nil)
	s, err := New([]Runner{&fakeRunner{name: "a"}}, WithUpdateGuard(g))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if s.updateGuard != UpdateGuard(g) {
		t.Errorf("update guard = %T, want the guard given", s.updateGuard)
	}
}

func TestObserverSeesEachRunnerStartAndStopInOrder(t *testing.T) {
	obs := &observed{}
	at := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	h := runScriptedWith(t, []Option{WithObserver(obs), WithClock(clocktest.New(at))}, newScripted("a"), newScripted("b"))
	h.cancelRun()
	if err := <-h.result; err != nil {
		t.Errorf("Run = %v, want nil", err)
	}
	h.finish()

	events := obs.all()
	checkOrder(t, "event", kinds(events), []string{
		"runner starting a", "runner started a", "runner starting b", "runner started b",
		"runner stopping b", "runner stopped b", "runner stopping a", "runner stopped a",
	})
	for _, e := range events {
		if !e.Time.Equal(at) || e.Err != nil {
			t.Errorf("event %q of %q: time %v, err %v; want %v and no error", e.Kind, e.Runner, e.Time, e.Err, at)
		}
	}
}

func TestObserverSeesEachFailureWithTheErrorRunReturns(t *testing.T) {
	boom := errors.New("boom")
	tests := []struct {
		name   string
		opts   []Option
		script func(h *harness)
		setup  func(a, b *scriptedRunner)
		want   []string
	}{
		{
			name:  "start failure",
			setup: func(_, b *scriptedRunner) { b.startErr = boom },
			want: []string{
				"runner starting a", "runner started a", "runner starting b", "runner failed b",
				"runner stopping b", "runner stopped b", "runner stopping a", "runner stopped a",
			},
		},
		{
			name:   "exit before shutdown",
			script: func(h *harness) { h.runners[0].exit(boom) },
			want: []string{
				"runner starting a", "runner started a", "runner starting b", "runner started b",
				"runner failed a", "runner stopping b", "runner stopped b", "runner stopping a", "runner stopped a",
			},
		},
		{
			name:  "stop error",
			setup: func(_, b *scriptedRunner) { b.stopErr = boom },
			script: func(h *harness) {
				h.cancelRun()
			},
			want: []string{
				"runner starting a", "runner started a", "runner starting b", "runner started b",
				"runner stopping b", "runner failed b", "runner stopped b", "runner stopping a", "runner stopped a",
			},
		},
		{
			name:  "isolated panic exit",
			opts:  []Option{WithPanicPolicy(PanicIsolate)},
			setup: func(_, b *scriptedRunner) { b.keepRunning = true },
			script: func(h *harness) {
				h.runners[1].panicExit(boom)
				<-h.waiting
				h.cancelRun()
			},
			want: []string{
				"runner starting a", "runner started a", "runner starting b", "runner started b",
				"runner failed b", "runner stopping b", "runner stopped b", "runner stopping a", "runner stopped a",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			obs := &observed{}
			a, b := newScripted("a"), newScripted("b")
			if tt.setup != nil {
				tt.setup(a, b)
			}
			h := launchRun(t, append([]Option{WithObserver(obs)}, tt.opts...), a, b)
			if tt.script != nil {
				for _, r := range h.runners {
					<-r.started
				}
				<-h.waiting
				tt.script(h)
			}
			err := <-h.result
			h.finish()

			events := obs.all()
			checkOrder(t, "event", kinds(events), tt.want)
			failed := eventOf(t, events, EventRunnerFailed)
			if !errors.Is(failed.Err, boom) || !errors.Is(err, failed.Err) {
				t.Errorf("failure event err = %v, want the error wrapping %v that Run returns (%v)", failed.Err, boom, err)
			}
		})
	}
}

func TestObserverSeesTheReloadEvents(t *testing.T) {
	boom := errors.New("boom")

	t.Run("applied", func(t *testing.T) {
		obs := &observed{}
		log := &reloadLog[int]{}
		h, sub := runReloading(t, func(context.Context) (int, error) { return 7, nil }, []Option{WithObserver(obs)},
			newReloading("a", log), newScripted("b"))
		hangup(sub)
		<-h.waiting
		h.cancelRun()
		if err := <-h.result; err != nil {
			t.Errorf("Run = %v, want nil", err)
		}
		h.finish()

		events := obs.all()
		started, applied := slices.IndexFunc(events, func(e Event) bool { return e.Kind == EventReloadStarted }),
			slices.IndexFunc(events, func(e Event) bool { return e.Kind == EventReloadApplied })
		if started < 0 || applied != started+1 {
			t.Fatalf("events = %v, want reload started followed by reload applied", kinds(events))
		}
		if got := events[applied].Runners; !slices.Equal(got, []string{"a"}) {
			t.Errorf("reload applied runners = %v, want [a]", got)
		}
	})

	t.Run("rejected", func(t *testing.T) {
		obs := &observed{}
		h, sub := runReloading(t, func(context.Context) (int, error) { return 0, boom }, []Option{WithObserver(obs)},
			newScripted("a"))
		hangup(sub)
		<-h.waiting
		h.cancelRun()
		if err := <-h.result; err != nil {
			t.Errorf("Run = %v, want nil", err)
		}
		h.finish()

		if e := eventOf(t, obs.all(), EventReloadRejected); !errors.Is(e.Err, boom) || e.Runner != "" {
			t.Errorf("reload rejected = %+v, want an error wrapping %v and no runner", e, boom)
		}
	})

	t.Run("failed", func(t *testing.T) {
		obs := &observed{}
		log := &reloadLog[int]{}
		a := newReloading("a", log)
		a.err = boom
		h, sub := runReloading(t, func(context.Context) (int, error) { return 7, nil }, []Option{WithObserver(obs)}, a)
		hangup(sub)
		err := <-h.result
		h.finish()

		events := obs.all()
		e := eventOf(t, events, EventReloadFailed)
		if e.Runner != "a" || !errors.Is(e.Err, boom) || !errors.Is(err, e.Err) {
			t.Errorf("reload failed = %+v, want runner a with the error Run returns (%v)", e, err)
		}
		checkOrder(t, "event", kinds(events)[len(events)-3:], []string{"reload failed a", "runner stopping a", "runner stopped a"})
	})
}

func TestObserverSeesTheUpdateEvents(t *testing.T) {
	boom := errors.New("boom")

	t.Run("booted and confirmed", func(t *testing.T) {
		obs := &observed{}
		g := newFakeGuard(nil)
		g.confirmErr = boom
		h := runScriptedWith(t, []Option{WithUpdateGuard(g), WithObserver(obs)}, newScripted("a"))
		h.cancelRun()
		if err := <-h.result; err != nil {
			t.Errorf("Run = %v, want nil", err)
		}
		h.finish()

		events := obs.all()
		checkOrder(t, "event", kinds(events), []string{
			"update booted", "runner starting a", "runner started a", "update confirmed",
			"runner stopping a", "runner stopped a",
		})
		if e := eventOf(t, events, EventUpdateConfirmed); !errors.Is(e.Err, boom) {
			t.Errorf("update confirmed err = %v, want %v", e.Err, boom)
		}
	})

	t.Run("rolled back", func(t *testing.T) {
		obs := &observed{}
		g := newFakeGuard(nil)
		g.rolledBack, g.bootErr = true, boom
		h := launchRun(t, []Option{WithUpdateGuard(g), WithObserver(obs)}, newScripted("a"))
		if err := <-h.result; !errors.Is(err, ErrRestartRequired) {
			t.Errorf("Run = %v, want ErrRestartRequired", err)
		}
		h.finish()

		events := obs.all()
		checkOrder(t, "event", kinds(events), []string{"update rolled back"})
		if !errors.Is(events[0].Err, boom) {
			t.Errorf("update rolled back err = %v, want %v", events[0].Err, boom)
		}
	})
}

func TestPanickingObserverIsRecoveredAndLoggedAndTheNextOneStillObserves(t *testing.T) {
	for _, policy := range []PanicPolicy{PanicFail, PanicIsolate} {
		t.Run(fmt.Sprint(policy), func(t *testing.T) {
			captured, logger := newCapture()
			obs := &observed{}
			h := runScriptedWith(t, []Option{
				WithLogger(logger), WithPanicPolicy(policy), WithObserver(panickingObserver{}), WithObserver(obs),
			}, newScripted("a"))
			h.cancelRun()
			if err := <-h.result; err != nil {
				t.Errorf("Run = %v, want nil", err)
			}
			h.finish()

			checkOrder(t, "event", kinds(obs.all()), []string{
				"runner starting a", "runner started a", "runner stopping a", "runner stopped a",
			})
			var panics []logged
			for _, r := range captured.all() {
				if r.msg == msgObserverPanicked {
					panics = append(panics, r)
				}
			}
			if len(panics) != 4 {
				t.Fatalf("%d %q records, want one per event (4)", len(panics), msgObserverPanicked)
			}
			r := panics[0]
			if r.level != slog.LevelError || r.attrs["event"].String() != string(EventRunnerStarting) ||
				r.attrs["panic"].Any() != "observer boom" || r.attrs["stack"].String() == "" {
				t.Errorf("record = %v %v, want Error with the event, the panic value and the stack", r.level, r.attrs)
			}
			if _, ok := r.attrs["runner"]; ok {
				t.Errorf("record carries a runner, want none")
			}
		})
	}
}

// reverser is an Observer that reverses the Runners of every Event it is given.
type reverser struct{}

func (reverser) Observe(_ context.Context, e Event) { slices.Reverse(e.Runners) }

func TestObserverEditingRunnersDoesNotReachTheNext(t *testing.T) {
	obs := &observed{}
	log := &reloadLog[int]{}
	h, sub := runReloading(t, func(context.Context) (int, error) { return 7, nil },
		[]Option{WithObserver(reverser{}), WithObserver(obs)}, newReloading("a", log), newReloading("b", log))
	hangup(sub)
	<-h.waiting
	h.cancelRun()
	if err := <-h.result; err != nil {
		t.Errorf("Run = %v, want nil", err)
	}
	h.finish()

	if got := eventOf(t, obs.all(), EventReloadApplied).Runners; !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("reload applied runners = %v, want [a b] in start order", got)
	}
}

func TestObserverWithTwoRunnersStoppingTogether(t *testing.T) {
	boom := errors.New("boom")
	obs := &observed{}
	a, b := newScripted("a"), newScripted("b")
	a.keepRunning, b.keepRunning = true, true
	h := runScriptedWith(t, []Option{WithObserver(obs)}, a, b)

	var wg sync.WaitGroup
	for _, r := range h.runners {
		wg.Go(func() { r.exit(fmt.Errorf("%s: %w", r.name, boom)) })
	}
	wg.Wait()
	err := <-h.result
	h.finish()

	if !errors.Is(err, boom) {
		t.Errorf("Run = %v, want it to wrap %v", err, boom)
	}
	events := obs.all()
	for _, name := range []string{"a", "b"} {
		got := kinds(ofRunner(events, name))
		// The exit is seen either before the stop, which Stopped then closes, or during it, which
		// the failure closes.
		failedFirst := []string{"runner starting " + name, "runner started " + name, "runner failed " + name,
			"runner stopping " + name, "runner stopped " + name}
		stoppingFirst := []string{"runner starting " + name, "runner started " + name, "runner stopping " + name,
			"runner failed " + name}
		if !slices.Equal(got, failedFirst) && !slices.Equal(got, stoppingFirst) {
			t.Errorf("events of %s = %v, want %v or %v", name, got, failedFirst, stoppingFirst)
		}
	}
}

// phaseEndingObserver ends the start phase on every EventRunnerStarting, as an Observe that
// outlasts the start timeout does.
type phaseEndingObserver struct{ ended *atomic.Bool }

func (o phaseEndingObserver) Observe(_ context.Context, e Event) {
	if e.Kind == EventRunnerStarting {
		o.ended.Store(true)
	}
}

func TestObserverOutlastingTheStartTimeoutEndsTheRunWithErrStartTimeout(t *testing.T) {
	var ready atomic.Int32
	var ended atomic.Bool
	runCtx, cancelRun := context.WithCancel(t.Context())
	defer cancelRun()
	r := Func("a", func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	})
	s, err := New([]Runner{r},
		WithObserver(phaseEndingObserver{ended: &ended}),
		// A run that reaches readiness ends there rather than waiting for a cancellation.
		WithReady(func() { ready.Add(1); cancelRun() }),
		WithLogger(logging.Discard()))
	if err != nil {
		t.Fatalf("New = %v", err)
	}
	// Done never closes, so the select always takes the nil Start, the order in which a Start
	// that ignores its expired context can win over the deadline.
	s.newStartContext = func(parent context.Context) (context.Context, context.CancelFunc) {
		return phaseContext{Context: context.WithoutCancel(parent), ended: &ended}, func() {}
	}

	if err := s.Run(runCtx); !errors.Is(err, ErrStartTimeout) {
		t.Errorf("Run = %v, want it to wrap %v", err, ErrStartTimeout)
	}
	checkReadyCalls(t, &ready, 0)
}

// observerFunc is an Observer that calls a function on every event.
type observerFunc func(Event)

func (f observerFunc) Observe(_ context.Context, e Event) { f(e) }

func TestObserverOutlastingTheGraceOnALateStartedEndsTheRunWithErrStopTimeout(t *testing.T) {
	baseline := runtime.NumGoroutine()
	r := newHeldStart("late")
	var ended atomic.Bool
	// The Observe of the late EventRunnerStarted ends the grace period and the Runner exits
	// together. Done never closes, so only the check made after the late started event sees the end.
	obs := observerFunc(func(e Event) {
		if e.Kind == EventRunnerStarted {
			ended.Store(true)
			r.exit(nil)
		}
	})
	s, err := New([]Runner{r}, WithObserver(obs), WithLogger(logging.Discard()))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	s.newStopContext = func(parent context.Context) (context.Context, context.CancelFunc) {
		return phaseContext{Context: context.WithoutCancel(parent), ended: &ended}, func() {}
	}
	runCtx, cancelRun := context.WithCancel(context.Background())
	defer cancelRun()
	result := make(chan error, 1)
	go func() { result <- s.Run(runCtx) }()

	<-r.entered
	cancelRun()
	<-r.stopped
	r.start <- func() error { return nil }
	err = <-result

	if !errors.Is(err, ErrStopTimeout) {
		t.Errorf("Run = %v, want it to wrap %v", err, ErrStopTimeout)
	}
	settle(t, baseline)
}
