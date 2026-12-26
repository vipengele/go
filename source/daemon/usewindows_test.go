package daemon

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"go.vipengele.org/cli/spec/paths"
	"go.vipengele.org/commons/execctx"
	"go.vipengele.org/host"
)

// scmBench is a Host with the companion of UseWindowsService, served by a fake SCM. It lives in a
// synctest bubble, whose time passes only while everything waits and which fails the test when a
// goroutine is left.
type scmBench struct {
	*hostRun
	h   *host.Host
	w   *windowsCompanion
	scm *fakeSCM
}

func inSCMBubble(t *testing.T, f func(t *testing.T, b *scmBench), opts ...host.Option) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		h := newTestHost(t, opts...)
		b := &scmBench{h: h, w: newWindowsCompanion(h), scm: newFakeSCM()}
		b.w.isWindowsService = func() (bool, error) { return true, nil }
		b.w.runWindowsService = b.scm.run
		h.Add(b.w)
		f(t, b)
	})
}

// start runs the Host with members.
func (b *scmBench) start(t *testing.T, members ...host.Service) {
	t.Helper()
	b.h.Add(members...)
	b.hostRun = runHost(t, b.h)
}

// startReady is start, up to the service running.
func (b *scmBench) startReady(t *testing.T, members ...host.Service) {
	t.Helper()
	b.start(t, members...)
	b.scm.expect(t, statusStartPending())
	b.scm.expect(t, statusRunning())
}

// ended fails the test unless the handler returned code, Run returns an error matching want, or nil
// when want is nil, and no status is left unread.
func (b *scmBench) ended(t *testing.T, code uint32, want error) {
	t.Helper()
	b.check(t, want)
	if got := b.scm.exitCode(t); got != code {
		t.Errorf("exit code = %d, want %d", got, code)
	}
	b.scm.quiet(t)
}

func TestUseWindowsServiceReportsRunningOnlyOnceReady(t *testing.T) {
	inSCMBubble(t, func(t *testing.T, b *scmBench) {
		a, started := newHosted("a"), make(chan struct{})
		a.onStart = func(context.Context) error { <-started; return nil }
		b.start(t, a)
		b.scm.expect(t, statusStartPending())
		b.scm.send(scmInterrogate)
		b.scm.expect(t, statusStartPending())
		synctest.Wait()
		a.checkCalls(t, "start")
		b.scm.quiet(t)

		close(started)
		b.scm.expect(t, statusRunning())
		b.scm.send(scmInterrogate)
		b.scm.expect(t, statusRunning())
		b.scm.send(scmStop)
		b.scm.expect(t, statusStopPending(defaultGrace))
		b.ended(t, 0, nil)
		a.checkCalls(t, "start", "stop")
	})
}

func TestUseWindowsServiceReportsRunningOnceTheStartTimeoutHasPassed(t *testing.T) {
	tests := []struct {
		name string
		task func(h *host.Host) func(context.Context) error
		// panics is that Run returns the isolated panic of the Task.
		panics bool
	}{
		{"a long task", func(*host.Host) func(context.Context) error {
			return func(ctx context.Context) error { <-ctx.Done(); return nil }
		}, false},
		{"a dropped batch", func(h *host.Host) func(context.Context) error {
			return func(context.Context) error { h.Add(newHosted("dropped")); panic("boom") }
		}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clock := newManualClock()
			inSCMBubble(t, func(t *testing.T, b *scmBench) {
				b.start(t, newHosted("a"), host.NewTask("task", tt.task(b.h)))
				b.scm.expect(t, statusStartPending())
				synctest.Wait()
				clock.Advance(defaultStartTimeout - 1)
				synctest.Wait()
				b.scm.quiet(t)
				clock.Advance(1)
				b.scm.expect(t, statusRunning())

				b.scm.send(scmStop)
				b.scm.expect(t, statusStopPending(defaultGrace))
				var isolated *host.PanicError
				if err := b.wait(t); errors.As(err, &isolated) != tt.panics || !tt.panics && err != nil {
					t.Errorf("Run = %v, want an isolated panic: %t", err, tt.panics)
				}
				if code := b.scm.exitCode(t); code != 0 {
					t.Errorf("exit code = %d, want 0", code)
				}
				b.scm.quiet(t)
			}, host.WithClock(clock), host.WithPanicPolicy(host.PanicIsolate))
		})
	}
}

func TestUseWindowsServiceReportsRunningOnceWhenReadyBeforeTheStartTimeout(t *testing.T) {
	clock := newManualClock()
	inSCMBubble(t, func(t *testing.T, b *scmBench) {
		b.startReady(t, newHosted("a"))
		synctest.Wait()
		clock.Advance(defaultStartTimeout)
		synctest.Wait()
		b.scm.quiet(t)
		b.scm.send(scmStop)
		b.scm.expect(t, statusStopPending(defaultGrace))
		b.ended(t, 0, nil)
	}, host.WithClock(clock))
}

func TestUseWindowsServiceLeavesNoTimerBehind(t *testing.T) {
	clock := newManualClock()
	inSCMBubble(t, func(t *testing.T, b *scmBench) {
		b.startReady(t, newHosted("a"))
		b.scm.send(scmStop)
		b.scm.expect(t, statusStopPending(defaultGrace))
		b.ended(t, 0, nil)
		synctest.Wait()
		if n := clock.pending(); n != 0 {
			t.Errorf("%d timers pending once Run returned, want none", n)
		}
	}, host.WithClock(clock))
}

func TestUseWindowsServiceStaysStopPendingWhenTheStartTimeoutPassesDuringTheStop(t *testing.T) {
	clock := newManualClock()
	inSCMBubble(t, func(t *testing.T, b *scmBench) {
		a := newHosted("a")
		stopping, release := a.holdStop()
		b.start(t, a, host.NewTask("task", func(ctx context.Context) error { <-ctx.Done(); return nil }))
		b.scm.expect(t, statusStartPending())
		synctest.Wait()
		b.cancel()
		<-stopping
		b.scm.expect(t, statusStopPending(time.Hour))
		clock.Advance(defaultStartTimeout)
		synctest.Wait()
		b.scm.quiet(t)
		close(release)
		b.ended(t, WindowsFailureExitCode, nil)
	}, host.WithClock(clock), host.WithGrace(time.Hour))
}

func TestUseWindowsServiceAnswersControlsWhileStopping(t *testing.T) {
	inSCMBubble(t, func(t *testing.T, b *scmBench) {
		a := newHosted("a")
		stopping, release := a.holdStop()
		b.startReady(t, a)
		b.scm.send(scmStop)
		<-stopping
		b.scm.expect(t, statusStopPending(time.Hour))
		for _, cmd := range []scmCmd{scmInterrogate, scmStop} {
			b.scm.send(cmd)
			b.scm.expect(t, statusStopPending(time.Hour))
		}
		close(release)
		b.ended(t, 0, nil)
	}, host.WithGrace(time.Hour))
}

func TestUseWindowsServiceStopRequestedByTheSCMExitsZero(t *testing.T) {
	boom := errors.New("boom")
	exits := func(err error) func(*hosted) {
		return func(a *hosted) { a.onStop = func(context.Context) error { a.exit(err); return nil } }
	}
	tests := []struct {
		name  string
		cmd   scmCmd
		setup func(*hosted)
		want  error
	}{
		{name: "stop", cmd: scmStop, setup: func(*hosted) {}},
		{name: "shutdown", cmd: scmShutdown, setup: func(*hosted) {}},
		{name: "stop error", cmd: scmStop, want: boom, setup: func(a *hosted) {
			a.onStop = func(context.Context) error { a.exit(nil); return boom }
		}},
		{name: "exit error", cmd: scmShutdown, setup: exits(boom), want: boom},
		{name: "restart", cmd: scmStop, setup: exits(ErrRestartRequired), want: ErrRestartRequired},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inSCMBubble(t, func(t *testing.T, b *scmBench) {
				a := newHosted("a")
				tt.setup(a)
				b.startReady(t, a)
				b.scm.send(tt.cmd)
				b.scm.expect(t, statusStopPending(3*time.Second))
				b.ended(t, 0, tt.want)
			}, host.WithGrace(3*time.Second))
		})
	}
}

func TestUseWindowsServiceAStopDuringStartStopsTheHost(t *testing.T) {
	inSCMBubble(t, func(t *testing.T, b *scmBench) {
		a := newHosted("a")
		a.onStart = func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
		b.start(t, a)
		b.scm.expect(t, statusStartPending())
		synctest.Wait()
		b.scm.send(scmShutdown)
		b.scm.expect(t, statusStopPending(defaultGrace))
		b.ended(t, 0, nil)
		a.checkCalls(t, "start", "stop")
	})
}

func TestUseWindowsServiceOtherEndingsExitNonZero(t *testing.T) {
	boom := errors.New("boom")
	restart := fmt.Errorf("a: %w", ErrRestartRequired)
	tests := []struct {
		name string
		end  func(b *scmBench, a, second *hosted)
		code uint32
		want error
	}{
		{"restart", func(_ *scmBench, a, _ *hosted) { a.exit(restart) }, WindowsRestartExitCode, ErrRestartRequired},
		{"error", func(_ *scmBench, a, _ *hosted) { a.exit(boom) }, WindowsFailureExitCode, boom},
		{"nil exit", func(_ *scmBench, a, _ *hosted) { a.exit(nil) }, WindowsFailureExitCode, host.ErrServiceExited},
		{"context ends", func(b *scmBench, _, _ *hosted) { b.cancel() }, WindowsFailureExitCode, nil},
		{"restart and a stop error", func(_ *scmBench, a, second *hosted) {
			second.onStop = func(context.Context) error { second.exit(nil); return boom }
			a.exit(restart)
		}, WindowsFailureExitCode, boom},
		{"panic with a restart", func(_ *scmBench, a, _ *hosted) {
			a.exit(&host.PanicError{Member: "a", Value: ErrRestartRequired})
		}, WindowsFailureExitCode, ErrRestartRequired},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inSCMBubble(t, func(t *testing.T, b *scmBench) {
				a, second := newHosted("a"), newHosted("second")
				b.startReady(t, a, second)
				tt.end(b, a, second)
				b.scm.expect(t, statusStopPending(defaultGrace))
				b.ended(t, tt.code, tt.want)
			})
		})
	}

	t.Run("start failure", func(t *testing.T) {
		inSCMBubble(t, func(t *testing.T, b *scmBench) {
			a := newHosted("a")
			a.onStart = func(context.Context) error { return boom }
			b.start(t, a)
			b.scm.expect(t, statusStartPending())
			b.scm.expect(t, statusStopPending(defaultGrace))
			b.ended(t, WindowsFailureExitCode, boom)
		})
	})
}

func TestUseWindowsServiceHintsAreTheTimeoutsOfTheHost(t *testing.T) {
	inSCMBubble(t, func(t *testing.T, b *scmBench) {
		b.start(t, newHosted("a"))
		b.scm.expect(t, scmStatus{State: scmStartPending, WaitHint: 120_000})
		b.scm.expect(t, statusRunning())
		b.scm.send(scmStop)
		b.scm.expect(t, statusStopPending(90*time.Minute))
		b.ended(t, 0, nil)
	}, host.WithStartTimeout(2*time.Minute), host.WithGrace(90*time.Minute))
}

// The members use up the grace period, or all but a moment of it, after which the Host waits for no
// Stop. A member abandoned is why Run returns host.ErrStopTimeout; the companion has by then exited, as
// the SCM asked for the stop.
func TestUseWindowsServiceTellsTheSCMBeforeRunReturnsOnceTheGracePeriodIsSpent(t *testing.T) {
	const grace = 3 * time.Second
	const inside = grace - 10*time.Millisecond
	tests := []struct {
		name string
		// stops is how long the member takes to stop, or zero when it outlasts the grace period.
		stops time.Duration
		// slow is how long the dispatcher takes to return once the handler has.
		slow, want time.Duration
		returned   bool
		err        error
	}{
		{"told in time", 0, time.Second, grace + time.Second, true, host.ErrStopTimeout},
		{"never told", 0, time.Hour, grace + windowsStopMargin, false, host.ErrStopTimeout},
		{"told in time, the grace period ending in Stop", inside, time.Second, inside + time.Second, true, nil},
		{"never told, the grace period ending in Stop", inside, time.Hour, inside + windowsStopMargin, false, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inSCMBubble(t, func(t *testing.T, b *scmBench) {
				told := make(chan struct{})
				b.w.runWindowsService = func(execute scmExecute) error {
					err := b.scm.run(execute)
					time.Sleep(tt.slow)
					close(told)
					return err
				}
				a := newHosted("a")
				_, release := a.holdStop()
				if tt.stops != 0 {
					a.onStop = func(context.Context) error { time.Sleep(tt.stops); a.exit(nil); return nil }
				}
				b.startReady(t, a)
				begun := time.Now()
				b.scm.send(scmStop)
				b.scm.expect(t, statusStopPending(grace))
				b.check(t, tt.err)
				if got := time.Since(begun); got != tt.want {
					t.Errorf("Run returned %v after the stop, want %v", got, tt.want)
				}
				if got := closed(told); got != tt.returned {
					t.Errorf("the SCM was told = %v as Run returned, want %v", got, tt.returned)
				}
				if code := b.scm.exitCode(t); code != 0 {
					t.Errorf("exit code = %d, want 0", code)
				}
				close(release)
				<-told
			}, host.WithGrace(grace))
		})
	}
}

func TestTheWindowsCompanionWaitsForTheSCMOnlyAtItsOwnTurnToStop(t *testing.T) {
	name := "windows-service"
	stopping := host.Event{Kind: host.EventStopping}
	turn := host.Event{Kind: host.EventMemberStopping, Member: name}
	other := host.Event{Kind: host.EventMemberStopping, Member: "a"}
	timedOut := host.Event{Kind: host.EventMemberFailed, Member: name, Err: host.ErrStopTimeout}
	type given struct {
		inGroup bool
		event   host.Event
	}
	tests := []struct {
		name string
		// idle is that no dispatcher was launched, and spent that the grace period has ended.
		idle, spent bool
		events      []given
		want        time.Duration
	}{
		{"its turn", false, false, []given{{false, stopping}, {false, turn}}, windowsStopMargin},
		{"its turn, the grace period spent", false, true, []given{{false, stopping}, {false, turn}}, windowsStopMargin},
		{"its turn, then its Stop timing out", false, true, []given{{false, stopping}, {false, turn}, {false, timedOut}}, windowsStopMargin},
		{"its turn, no dispatcher launched", true, false, []given{{false, stopping}, {false, turn}}, 0},
		{"a namesake's turn", false, true, []given{{false, stopping}, {true, turn}}, 0},
		{"a namesake's turn before the stop phase", false, false, []given{{true, turn}}, 0},
		{"another member's turn", false, true, []given{{false, stopping}, {false, other}}, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inSCMBubble(t, func(t *testing.T, b *scmBench) {
				// A dispatcher that never returns.
				b.w.dispatches = !tt.idle
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if tt.spent {
					cancel()
				}
				ofHost, done := execctx.Child(ctx)
				defer done()
				ofGroup, done := execctx.Child(ofHost)
				defer done()
				begun := time.Now()
				for _, g := range tt.events {
					ctx := ofHost
					if g.inGroup {
						ctx = ofGroup
					}
					b.w.Observe(ctx, g.event)
				}
				if got := time.Since(begun); got != tt.want {
					t.Errorf("Observe waited %v, want %v", got, tt.want)
				}
			})
		})
	}
}

// turnObserver is an Observer that calls f at the EventMemberStopping of the companion.
type turnObserver func()

func (f turnObserver) Observe(_ context.Context, e host.Event) {
	if e.Kind == host.EventMemberStopping && e.Member == "windows-service" {
		f()
	}
}

// An Observer called after the companion uses up the grace period, which so ends before the Host calls
// the companion's Stop, without waiting for it.
func TestUseWindowsServiceTellsTheSCMWhenTheGracePeriodEndsJustBeforeItsStop(t *testing.T) {
	const grace = 3 * time.Second
	inSCMBubble(t, func(t *testing.T, b *scmBench) {
		told := make(chan struct{})
		b.w.runWindowsService = func(execute scmExecute) error {
			err := b.scm.run(execute)
			time.Sleep(time.Second)
			close(told)
			return err
		}
		b.startReady(t, observingMember{newHosted("late"), turnObserver(func() {
			time.Sleep(grace)
			if closed(b.w.Done()) {
				t.Error("the companion exited before its Stop, as if the dispatcher had failed")
			}
		})})
		b.cancel()
		b.scm.expect(t, statusStopPending(grace))
		b.check(t, host.ErrStopTimeout)
		if !closed(told) {
			t.Error("the SCM was not told as Run returned")
		}
		if code := b.scm.exitCode(t); code != WindowsFailureExitCode {
			t.Errorf("exit code = %d, want %d", code, WindowsFailureExitCode)
		}
		<-told
	}, host.WithGrace(grace))
}

// heldGroup is a Group in a Service of another type, whose Stop first waits for release. The Host
// abandons it at the end of the grace period, as it does no *host.Group.
type heldGroup struct {
	host.Service
	release <-chan struct{}
}

func (g heldGroup) Stop(ctx context.Context) error {
	<-g.release
	return g.Service.Stop(ctx)
}

func TestUseWindowsServiceIsNotEndedByTheStopOfANamesake(t *testing.T) {
	t.Run("stopped before the companion", func(t *testing.T) {
		inSCMBubble(t, func(t *testing.T, b *scmBench) {
			namesake := newHosted("windows-service")
			stopping, release := namesake.holdStop()
			b.startReady(t, host.NewGroup("group", namesake))
			b.scm.send(scmStop)
			b.scm.expect(t, statusStopPending(defaultGrace))
			<-stopping
			synctest.Wait()
			if len(b.scm.code) != 0 {
				t.Error("the service ended at the stop of a namesake")
			}
			close(release)
			b.ended(t, 0, nil)
		})
	})

	t.Run("still running at the companion's turn", func(t *testing.T) {
		inSCMBubble(t, func(t *testing.T, b *scmBench) {
			release := make(chan struct{})
			b.startReady(t, heldGroup{host.NewGroup("group", newHosted("windows-service")), release})
			b.scm.send(scmStop)
			b.scm.expect(t, statusStopPending(defaultGrace))
			b.check(t, host.ErrStopTimeout)
			if !closed(b.w.dispatched) {
				t.Error("the SCM was not told as Run returned")
			}
			close(release)
			if code := b.scm.exitCode(t); code != 0 {
				t.Errorf("exit code = %d, want 0", code)
			}
		})
	})
}

func TestUseWindowsServiceIsStoppedOnlyOnceTheLockIsReleased(t *testing.T) {
	inSCMBubble(t, func(t *testing.T, b *scmBench) {
		opts := paths.Options{RuntimeDir: t.TempDir()}
		UseInstanceLock(b.h, lockIdentity(), opts)
		b.w.runWindowsService = func(execute scmExecute) error {
			err := b.scm.run(execute)
			checkFree(t, opts)
			return err
		}
		b.startReady(t, newHosted("a"))
		checkHeldIn(t, opts, "while the service runs")
		b.scm.send(scmStop)
		b.scm.expect(t, statusStopPending(defaultGrace))
		b.ended(t, 0, nil)
	})
}

// checkOnce fails the test unless err joins a single error, matching want when that is not nil.
func checkOnce(t *testing.T, err, want error) {
	t.Helper()
	if got := joined(t, err); len(got) != 1 || want != nil && !errors.Is(err, want) {
		t.Errorf("Run = %v, want one error matching %v", err, want)
	}
}

func TestUseWindowsServiceDispatcherErrors(t *testing.T) {
	dispatch := errors.New("dispatch")
	// notStarted runs a Host whose dispatcher returns err without calling the handler.
	notStarted := func(t *testing.T, err, want error) {
		inSCMBubble(t, func(t *testing.T, b *scmBench) {
			b.w.runWindowsService = func(scmExecute) error { return err }
			a := newHosted("a")
			b.start(t, a)
			checkOnce(t, b.wait(t), want)
			a.checkCalls(t)
		})
	}
	t.Run("without a run", func(t *testing.T) { notStarted(t, dispatch, dispatch) })
	t.Run("no error and no run", func(t *testing.T) { notStarted(t, nil, nil) })

	t.Run("at the end", func(t *testing.T) {
		inSCMBubble(t, func(t *testing.T, b *scmBench) {
			b.scm.runErr = dispatch
			a := newHosted("a")
			b.startReady(t, a)
			a.exit(ErrRestartRequired)
			b.scm.expect(t, statusStopPending(defaultGrace))
			if err := b.wait(t); !errors.Is(err, dispatch) || !errors.Is(err, ErrRestartRequired) {
				t.Errorf("Run = %v, want the restart joined with %v", err, dispatch)
			}
			if code := b.scm.exitCode(t); code != WindowsRestartExitCode {
				t.Errorf("exit code = %d, want %d", code, WindowsRestartExitCode)
			}
		})
	})

	t.Run("at the end of a stop by the SCM", func(t *testing.T) {
		inSCMBubble(t, func(t *testing.T, b *scmBench) {
			b.scm.runErr = dispatch
			b.startReady(t, newHosted("a"))
			b.scm.send(scmStop)
			b.scm.expect(t, statusStopPending(defaultGrace))
			b.ended(t, 0, dispatch)
		})
	})

	t.Run("mid-run", func(t *testing.T) {
		inSCMBubble(t, func(t *testing.T, b *scmBench) {
			fail := make(chan struct{})
			b.w.runWindowsService = func(execute scmExecute) error {
				go func() { _ = b.scm.run(execute) }()
				<-fail
				return dispatch
			}
			a := newHosted("a")
			b.startReady(t, a)
			close(fail)
			checkOnce(t, b.wait(t), dispatch)
			a.checkCalls(t, "start", "stop")
			b.scm.exitCode(t)
		})
	})
}

func TestUseWindowsServiceStartTimeoutWhileConnecting(t *testing.T) {
	inSCMBubble(t, func(t *testing.T, b *scmBench) {
		b.w.runWindowsService = func(execute scmExecute) error {
			// Past the start timeout and the grace period, 30 and 10 seconds.
			time.Sleep(42 * time.Second)
			return b.scm.run(execute)
		}
		a := newHosted("a")
		b.start(t, a)
		b.check(t, host.ErrStartTimeout)
		a.checkCalls(t)
		// The handler called after all ends at once.
		if code := b.scm.exitCode(t); code != WindowsFailureExitCode {
			t.Errorf("exit code = %d, want %d", code, WindowsFailureExitCode)
		}
	})
}

func TestUseWindowsServiceCheckErrorIsAStartFailure(t *testing.T) {
	inSCMBubble(t, func(t *testing.T, b *scmBench) {
		probe := errors.New("probe")
		b.w.isWindowsService = func() (bool, error) { return false, probe }
		a := newHosted("a")
		b.start(t, a)
		b.check(t, probe)
		a.checkCalls(t)
		b.scm.quiet(t)
	})
}

func TestTheWindowsCompanionGoesToNoSCMOnceStopped(t *testing.T) {
	inSCMBubble(t, func(t *testing.T, b *scmBench) {
		b.w.runWindowsService = func(scmExecute) error { t.Error("dispatcher launched"); return nil }
		if err := b.w.Stop(t.Context()); err != nil {
			t.Errorf("Stop = %v, want nil", err)
		}
		if err := b.w.Start(t.Context()); !errors.Is(err, context.Canceled) {
			t.Errorf("Start = %v, want one wrapping %v", err, context.Canceled)
		}
	})
}

func TestUseWindowsServiceAddsTheWindowsServiceMember(t *testing.T) {
	h := newTestHost(t)
	UseWindowsService(h)
	members := h.Members()
	if len(members) != 1 || members[0].Name() != "windows-service" {
		t.Errorf("members = %v, want windows-service alone", members)
	}
}

func TestUseWindowsServiceOutsideTheSCMIdlesUntilStopped(t *testing.T) {
	h, a := newTestHost(t), newHosted("a")
	UseWindowsService(h)
	ready := make(readiness)
	h.Add(a, observingMember{newHosted("ready"), ready})
	r := runHost(t, h)
	<-ready
	r.cancel()
	r.check(t, nil)
	a.checkCalls(t, "start", "stop")

	h = newTestHost(t)
	UseWindowsService(h)
	h.Add(host.NewTask("work", func(context.Context) error { return nil }))
	runHost(t, h).check(t, nil)
}
