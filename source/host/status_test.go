package host

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// scripted is a Service whose run a test drives: it reports what report receives and returns what
// exit receives, or the end of its context.
type scripted struct {
	Service
	report chan Status
	exit   chan error
}

func newScripted(name string) *scripted {
	s := &scripted{report: make(chan Status), exit: make(chan error)}
	s.Service = NewService(name, func(ctx context.Context, report func(Status)) error {
		for {
			select {
			case status := <-s.report:
				report(status)
			case err := <-s.exit:
				return err
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	})
	return s
}

// statuses returns the Status of every member of h, each as its name and Status.
func statuses(h *Host) []string {
	var all []string
	for _, m := range h.Status() {
		all = append(all, fmt.Sprintf("%s %v", m.Name, m.Status))
	}
	return all
}

func TestTheStatusOfEachMemberIsKeptInStartOrder(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		h := b.build()
		if got := h.Status(); len(got) != 0 {
			t.Errorf("Status before Run = %v, want none", got)
		}
		db, web := newScripted("db"), newScripted("web")
		release := make(chan struct{})
		task := NewTask("task", func(context.Context) error { <-release; return nil })
		b.start(NewGroup("g", db), task, b.fake("silent"), web)
		equal(t, "statuses", statuses(h), []string{"g starting", "db starting"})

		db.report <- Waiting("the database is down")
		synctest.Wait()
		equal(t, "statuses", statuses(h),
			[]string{"g running", "db waiting: the database is down", "task running", "silent running", "web starting"})

		web.report <- Running()
		db.report <- Running()
		close(release)
		synctest.Wait()
		equal(t, "statuses", statuses(h),
			[]string{"g running", "db running", "task completed", "silent running", "web running"})

		// A service may wait again, and fails all the same.
		db.report <- Waiting("the database is down again")
		synctest.Wait()
		if got := statuses(h)[1]; got != "db waiting: the database is down again" {
			t.Errorf("status = %s, want it waiting again", got)
		}
		db.exit <- errBoom
		wantErrors(t, b.returned(), errBoom)
		equal(t, "statuses", statuses(h), []string{
			`g failed: host: "g": host: "db": boom`, `db failed: host: "db": boom`, "task completed", "silent completed", "web completed",
		})
	})
}

func TestAWaitingServiceHoldsUpNeitherTheNextMemberNorReady(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		obs, db := &observed{}, newScripted("db")
		b.run([]Option{WithObserver(obs)}, db, b.fake("health"))
		equal(t, "starts", b.of("start"), nil)
		db.report <- Waiting("down")
		synctest.Wait()
		equal(t, "starts", b.of("start"), []string{"health"})
		// The start timeout does not bound the wait.
		b.clock.Advance(10 * defaultStartTimeout)
		b.stillRunning()
		db.report <- Waiting("down")
		db.report <- Waiting("still down")
		synctest.Wait()
		equal(t, "statuses", statuses(b.host), []string{"db waiting: still down", "health running"})
		db.report <- Running()
		synctest.Wait()
		equal(t, "events", obs.kinds(), []string{
			"member starting db", "member status db waiting", "member started db",
			"member starting health", "member status health running", "member started health",
			"ready",
			"member status db waiting", "member status db running",
		})
		b.cancel()
		if err := b.returned(); err != nil {
			t.Errorf("run = %v, want nil", err)
		}
	})
}

func TestAServiceThatNeverReportsFailsTheStartWithATimeoutThatNamesIt(t *testing.T) {
	for name, wrap := range map[string]func(Service) Service{
		"alone": func(s Service) Service { return s }, "in a group": func(s Service) Service { return NewGroup("g", s) },
	} {
		t.Run(name, func(t *testing.T) {
			inBubble(t, func(t *testing.T, b *bench) {
				s := newScripted("silent")
				b.run(nil, wrap(s), b.fake("next"))
				b.clock.Advance(defaultStartTimeout - 1)
				b.stillRunning()
				b.clock.Advance(1)
				err := b.returned()
				wantErrors(t, err, ErrStartTimeout)
				if !strings.Contains(err.Error(), `"silent"`) {
					t.Errorf("error = %v, want it to name the service", err)
				}
				equal(t, "starts", b.of("start"), nil)
				all := b.host.Status()
				if got := all[len(all)-1]; got.Name != "silent" || !errors.Is(got.Status.Err, ErrStartTimeout) {
					t.Errorf("status = %v, want silent failed by the timeout", got)
				}
			})
		})
	}
}

func TestARunThatEndsBeforeItReportsIsAFailedStart(t *testing.T) {
	for name, tt := range map[string]struct {
		run  func() error
		want error
	}{
		"error": {func() error { return errBoom }, errBoom},
		"nil":   {func() error { return nil }, ErrServiceExited},
		"panic": {func() error { panic(errBoom) }, errBoom},
	} {
		t.Run(name, func(t *testing.T) {
			inBubble(t, func(t *testing.T, b *bench) {
				obs := &observed{}
				// A failed start stops everything, a panic under PanicIsolate too.
				b.run([]Option{WithObserver(obs), WithPanicPolicy(PanicIsolate)},
					NewService("s", func(context.Context, func(Status)) error { return tt.run() }), b.fake("next"))
				err := b.returned()
				wantErrors(t, err, tt.want)
				if panicked := errors.As(err, new(*PanicError)); panicked != (name == "panic") {
					t.Errorf("error = %#v, want a *PanicError for a panic alone", err)
				}
				equal(t, "starts", b.of("start"), nil)
				equal(t, "events", obs.kinds()[:3], []string{"member starting s", "member status s failed", "member failed s"})
			})
		})
	}
}

// endsWithRun is a context that has ended, and holds up whoever waits for that until run has too.
type endsWithRun struct {
	context.Context
	ended <-chan struct{}
}

func (c endsWithRun) Done() <-chan struct{} {
	<-c.ended
	return c.Context.Done()
}

func TestAReportWinsOverTheEndOfRunAndOfTheContext(t *testing.T) {
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	// A select picks at random among the channels that are ready, so one round proves nothing.
	for range 50 {
		s := newFunc("s", func(_ context.Context, report func(Status)) error { report(Running()); return errBoom }, nil)
		if err := s.Start(endsWithRun{ended, s.done}); err != nil {
			t.Fatalf("Start of a run that reports and returns = %v, want nil", err)
		}
		if err := s.Err(); !errors.Is(err, errBoom) {
			t.Fatalf("Err = %v, want %v", err, errBoom)
		}
	}
}

func TestAStopBeforeTheFirstReportIsNoFailure(t *testing.T) {
	for name, end := range map[string]func(context.Context) error{
		"nil": func(context.Context) error { return nil }, "context error": context.Context.Err,
	} {
		t.Run(name, func(t *testing.T) {
			inBubble(t, func(t *testing.T, b *bench) {
				b.run(nil, NewService("s", func(ctx context.Context, _ func(Status)) error { <-ctx.Done(); return end(ctx) }))
				b.cancel()
				if err := b.returned(); err != nil {
					t.Errorf("run = %v, want nil", err)
				}
				equal(t, "statuses", statuses(b.host), []string{"s completed"})
			})
		})
	}
}

func TestTheFailureOfARunTheStartGaveUpOnIsReported(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		b.run(nil, NewService("s", func(ctx context.Context, _ func(Status)) error { <-ctx.Done(); return errBoom }))
		b.clock.Advance(defaultStartTimeout)
		wantErrors(t, b.returned(), ErrStartTimeout, errBoom)
	})
}

func TestAStopEndsAStartThatStillWaitsForAReport(t *testing.T) {
	running := make(chan struct{})
	s := NewService("s", func(ctx context.Context, _ func(Status)) error { close(running); <-ctx.Done(); return nil })
	started := make(chan error)
	go func() { started <- s.Start(t.Context()) }()
	<-running
	if err := s.Stop(t.Context()); err != nil {
		t.Errorf("Stop = %v, want nil", err)
	}
	if err := <-started; !errors.Is(err, context.Canceled) {
		t.Errorf("Start = %v, want %v", err, context.Canceled)
	}
}

func TestStopReturnsTheFailureOfARunTheStartGaveUpOn(t *testing.T) {
	s := NewService("s", func(ctx context.Context, _ func(Status)) error { <-ctx.Done(); return errBoom })
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := s.Start(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("Start = %v, want %v", err, context.Canceled)
	}
	if err := s.Stop(t.Context()); !errors.Is(err, errBoom) {
		t.Errorf("Stop = %v, want %v", err, errBoom)
	}
}

func TestAWrappedServiceReportsAsTheMemberItIs(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		s := newScripted("s")
		b.run(nil, wrapped{s})
		s.report <- Waiting("down")
		synctest.Wait()
		equal(t, "statuses", statuses(b.host), []string{"s waiting: down"})
		b.cancel()
		if err := b.returned(); err != nil {
			t.Errorf("run = %v, want nil", err)
		}
	})
}

func TestReportingAStatusTheHostSetsIsAPanicOfTheService(t *testing.T) {
	for _, status := range []Status{{}, {State: StateStarting}, {State: StateCompleted}, {State: StateFailed, Err: errBoom}} {
		s := NewService("s", func(_ context.Context, report func(Status)) error { report(status); return nil })
		if err := s.Start(t.Context()); !errors.As(err, new(*PanicError)) {
			t.Errorf("Start with %q reported = %v, want a *PanicError", status.State, err)
		}
	}
}

func TestAServiceStartedInTheRunOfAnotherDoesNotReportForIt(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		b.run(nil, NewService("db", func(ctx context.Context, report func(Status)) error {
			report(Waiting("down"))
			if err := NewTask("probe", func(context.Context) error { return nil }).Start(ctx); err != nil {
				return err
			}
			<-ctx.Done()
			return nil
		}))
		equal(t, "statuses", statuses(b.host), []string{"db waiting: down"})
		b.cancel()
		if err := b.returned(); err != nil {
			t.Errorf("run = %v, want nil", err)
		}
	})
}

func TestAGroupStartedInTheRunOfAServiceIsNoPartOfTheHost(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		b.run(nil, NewService("db", func(ctx context.Context, report func(Status)) error {
			private := NewGroup("private", NewTask("probe", func(context.Context) error { return errBoom }))
			// The failure may come within Start or after it, and is the service's own to handle.
			if private.Start(ctx) == nil {
				<-private.Done()
			}
			_ = private.Stop(ctx)
			report(Running())
			<-ctx.Done()
			return nil
		}))
		equal(t, "statuses", statuses(b.host), []string{"db running"})
		b.cancel()
		if err := b.returned(); err != nil {
			t.Errorf("run = %v, want nil", err)
		}
	})
}

func TestAReportAfterRunHasReturnedChangesNothing(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		var leaked func(Status)
		b.run([]Option{WithPanicPolicy(PanicIsolate)}, b.fake("a"), NewService("s", func(_ context.Context, report func(Status)) error {
			leaked = report
			report(Waiting("down"))
			panic(errBoom)
		}))
		leaked(Running())
		if got := b.host.Status()[1].Status; got.State != StateFailed || !errors.Is(got.Err, errBoom) {
			t.Errorf("status = %v, want the failure", got)
		}
		b.cancel()
		wantErrors(t, b.returned(), errBoom)
	})
}

// uncomparable is an error that panics when compared with ==.
type uncomparable []string

func (uncomparable) Error() string { return "uncomparable" }

func TestAFailureWithAnUncomparableErrorIsAStatusLikeAnyOther(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		s := b.fake("s")
		s.onStop = func(context.Context) error { return uncomparable{"stop"} }
		s.onStart = func(context.Context) error { return uncomparable{"start"} }
		b.run(nil, s)
		if err := b.returned(); err == nil {
			t.Error("run = nil, want the failures")
		}
		if got := b.host.Status()[0].Status; got.State != StateFailed || !errors.As(got.Err, new(uncomparable)) {
			t.Errorf("status = %v, want the start failure", got)
		}
	})
}

func TestTheStoppingEventCarriesTheFailureThatStopsTheHost(t *testing.T) {
	for name, tt := range map[string]struct {
		exit, want error
	}{"failure": {errBoom, errBoom}, "stop request": {ErrStop, nil}} {
		t.Run(name, func(t *testing.T) {
			inBubble(t, func(t *testing.T, b *bench) {
				obs, a := &observed{}, b.fake("a")
				b.run([]Option{WithObserver(obs)}, a)
				a.exit(tt.exit)
				_ = b.returned()
				i := slices.IndexFunc(obs.events, func(e Event) bool { return e.Kind == EventStopping })
				if got := obs.events[i].Err; !errors.Is(got, tt.want) {
					t.Errorf("Err = %v, want %v", got, tt.want)
				}
			})
		})
	}
	t.Run("late member", func(t *testing.T) {
		inBubble(t, func(t *testing.T, b *bench) {
			obs := &observed{}
			b.run([]Option{WithObserver(obs)}, b.fake("a"))
			b.host.Add(b.fake("late"))
			wantErrors(t, b.returned(), ErrLateAdd)
			i := slices.IndexFunc(obs.events, func(e Event) bool { return e.Kind == EventStopping })
			if got := obs.events[i].Err; !errors.Is(got, ErrLateAdd) {
				t.Errorf("Err = %v, want %v", got, ErrLateAdd)
			}
		})
	})
}

func TestTheStoppingEventCarriesTheFailureAGroupStopsTheHostFor(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		obs := &observed{}
		setup := NewGroup("setup", NewTask("task", func(context.Context) error { return nil }))
		b.run([]Option{WithObserver(obs)}, setup, b.fake("a"))
		setup.Add(b.fake("late"))
		wantErrors(t, b.returned(), ErrGroupStarted)
		i := slices.IndexFunc(obs.events, func(e Event) bool { return e.Kind == EventStopping })
		if got := obs.events[i].Err; !errors.Is(got, ErrGroupStarted) {
			t.Errorf("Err = %v, want %v", got, ErrGroupStarted)
		}
	})
}

func TestStatusIsPolledWhileServicesReport(t *testing.T) {
	h := newHost(t, nil)
	const services = 4
	for n := range services {
		h.Add(NewGroup(fmt.Sprint("group ", n), NewService("s", func(ctx context.Context, report func(Status)) error {
			var reporting sync.WaitGroup
			reporting.Add(1)
			go func() {
				defer reporting.Done()
				for i := range 100 {
					report(Waiting(fmt.Sprint(i)))
				}
			}()
			reporting.Wait()
			report(Running())
			<-ctx.Done()
			return nil
		})))
	}
	ctx, cancel := context.WithCancel(t.Context())
	result := make(chan error, 1)
	go func() { result <- h.Run(ctx) }()

	deadline := time.After(10 * time.Second)
	for {
		all := h.Status()
		if len(all) == 2*services && !slices.ContainsFunc(all, func(m MemberStatus) bool { return m.Status.State != StateRunning }) {
			break
		}
		select {
		case <-deadline:
			t.Fatalf("statuses = %v, want all running", all)
		default:
		}
	}
	cancel()
	if err := <-result; err != nil {
		t.Errorf("Run = %v, want nil", err)
	}
}
