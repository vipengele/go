package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"go.vipengele.org/cli/spec/paths"
	"go.vipengele.org/daemon/systemd"
	"go.vipengele.org/host"
	"go.vipengele.org/httpserver/health"
)

// updateEvents returns the events of o about the update guard and the start of members, but those of
// the companions, each as its kind and member.
func updateEvents(o *hostEvents, members ...string) []string {
	var out []string
	for _, e := range o.of(host.EventMemberStarted, host.EventReady, host.EventStopping,
		host.EventUpdateBooted, host.EventUpdateRolledBack, host.EventUpdateConfirmed) {
		switch {
		case e.Member == "":
			out = append(out, string(e.Kind))
		case slices.Contains(members, e.Member):
			out = append(out, string(e.Kind)+" "+e.Member)
		}
	}
	return out
}

func TestUseUpdateGuardBootsBeforeAnyStartAndConfirmsOnceReady(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		boom := errors.New("boom")
		events, observed, g := &eventLog{}, &hostEvents{}, newFakeGuard(nil)
		g.events, g.confirmErr = events, boom
		logs, logger := newCapture()
		h, a, started := newTestHost(t, host.WithObserver(observed), host.WithLogger(logger)), newHosted("a"), make(chan struct{})
		a.onStart = func(context.Context) error { events.add("start a"); <-started; return nil }
		h.Add(a)
		UseUpdateGuard(h, g)
		r := runHost(t, h)
		synctest.Wait()
		checkOrder(t, "events", events.all(), []string{"boot", "start a"})
		close(started)
		synctest.Wait()
		checkOrder(t, "events", events.all(), []string{"boot", "start a", "confirm"})
		// The error of Confirm is logged and the run goes on.
		checkGuardRecord(t, guardRecords(logs), slog.LevelError, msgUpdateConfirmFailed, boom)
		a.checkCalls(t, "start")
		r.cancel()
		r.check(t, nil)
		checkCount(t, "Boot", &g.boots, 1)
		checkCount(t, "Confirm", &g.confirms, 1)
		checkOrder(t, "event", updateEvents(observed, "a"),
			[]string{"update booted", "member started a", "ready", "update confirmed", "stopping"})
		if e := observed.of(host.EventUpdateConfirmed)[0]; !errors.Is(e.Err, boom) {
			t.Errorf("update confirmed err = %v, want %v", e.Err, boom)
		}
	})
}

func TestAConfirmationWhoseBackupStaysIsNotLoggedAsAFailure(t *testing.T) {
	kept := fmt.Errorf("remove tool.old: %w", ErrBackupKept)
	logs, logger := newCapture()
	confirmUpdate(t.Context(), &fakeGuard{confirmErr: kept}, logger)
	checkGuardRecord(t, guardRecords(logs), slog.LevelWarn, msgUpdateBackupKept, kept)
}

func TestUseUpdateGuardABootErrorStartsNothing(t *testing.T) {
	boom := errors.New("boom")
	g, observed := newFakeGuard(nil), &hostEvents{}
	g.bootErr = boom
	h, a := newTestHost(t, host.WithObserver(observed)), newHosted("a")
	h.Add(a)
	UseUpdateGuard(h, g)
	err := runHost(t, h).wait(t)
	if !errors.Is(err, boom) || RestartRequested(err) {
		t.Errorf("Run = %v, want %v and no requested restart", err, boom)
	}
	a.checkCalls(t)
	checkCount(t, "Confirm", &g.confirms, 0)
	if e := observed.of(host.EventUpdateBooted); len(e) != 1 || !errors.Is(e[0].Err, boom) {
		t.Errorf("update booted = %+v, want one with %v", e, boom)
	}
}

func TestUseUpdateGuardARollbackRequestsARestartAndStartsNothing(t *testing.T) {
	storeErr := errors.New("store failed")
	for name, bootErr := range map[string]error{"recorded": nil, "record not stored": storeErr} {
		t.Run(name, func(t *testing.T) {
			g, observed := newFakeGuard(nil), &hostEvents{}
			g.rolledBack, g.bootErr = true, bootErr
			logs, logger := newCapture()
			h, a := newTestHost(t, host.WithObserver(observed), host.WithLogger(logger)), newHosted("a")
			h.Add(a)
			UseUpdateGuard(h, g)
			err := runHost(t, h).wait(t)
			if !RestartRequested(err) || errors.Is(err, storeErr) {
				t.Errorf("Run = %v, want a requested restart alone", err)
			}
			a.checkCalls(t)
			checkCount(t, "Confirm", &g.confirms, 0)
			checkOrder(t, "event", updateEvents(observed, "a"), []string{"update rolled back", "stopping"})
			if e := observed.of(host.EventUpdateRolledBack)[0]; !errors.Is(e.Err, bootErr) {
				t.Errorf("update rolled back err = %v, want %v", e.Err, bootErr)
			}
			if bootErr != nil {
				checkGuardRecord(t, guardRecords(logs), slog.LevelWarn, msgUpdateRollbackUnrecorded, storeErr)
			} else if records := guardRecords(logs); len(records) != 0 {
				t.Errorf("update guard records = %v, want none", records)
			}
		})
	}
}

func TestUseUpdateGuardNeverConfirmsAHostThatIsNotReady(t *testing.T) {
	boom := errors.New("boom")
	tests := []struct {
		name string
		add  func(h *host.Host)
		want error // nil for a run the test cancels
	}{
		{name: "start failure", want: boom, add: func(h *host.Host) {
			a := newHosted("a")
			a.onStart = func(context.Context) error { return boom }
			h.Add(a)
		}},
		{name: "stopped while starting", add: func(h *host.Host) {
			a := newHosted("a")
			a.onStart = func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
			h.Add(a)
		}},
		{name: "stopped while a task runs", add: func(h *host.Host) {
			h.Add(host.NewTask("task", func(ctx context.Context) error { <-ctx.Done(); return nil }))
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				g, h := newFakeGuard(nil), newTestHost(t)
				UseUpdateGuard(h, g)
				tt.add(h)
				r := runHost(t, h)
				synctest.Wait()
				r.cancel()
				r.check(t, tt.want)
				checkCount(t, "Boot", &g.boots, 1)
				checkCount(t, "Confirm", &g.confirms, 0)
			})
		})
	}

	t.Run("batch dropped", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			g, h := newFakeGuard(nil), newTestHost(t, host.WithPanicPolicy(host.PanicIsolate))
			UseUpdateGuard(h, g)
			dropped := newHosted("dropped")
			h.Add(newHosted("a"), host.NewTask("task", func(context.Context) error { h.Add(dropped); panic("boom") }))
			r := runHost(t, h)
			synctest.Wait()
			dropped.checkCalls(t)
			r.cancel()
			if err := r.wait(t); err == nil {
				t.Error("Run = nil, want the isolated panic")
			}
			checkCount(t, "Confirm", &g.confirms, 0)
		})
	})
}

func TestUseUpdateGuardConfirmDelaysNeitherSystemdReadyNorTheRunningStatus(t *testing.T) {
	t.Run("systemd", func(t *testing.T) {
		path, conn := sdNotifySocket(t)
		g := newFakeGuard(nil)
		g.holdConfirm = true
		h := newTestHost(t, host.WithLookupEnv(sdEnv{"NOTIFY_SOCKET": path}.lookup))
		UseUpdateGuard(h, g)
		UseSystemd(h)
		h.Add(newHosted("a"))
		r := runHost(t, h)
		<-g.confirmEntered
		sdReceive(t, conn, systemd.Ready)
		close(g.confirmRelease)
		r.cancel()
		r.check(t, nil)
		sdReceive(t, conn, systemd.Stopping)
	})
	t.Run("windows service", func(t *testing.T) {
		inSCMBubble(t, func(t *testing.T, b *scmBench) {
			g := newFakeGuard(nil)
			g.holdConfirm = true
			UseUpdateGuard(b.h, g)
			b.startReady(t, newHosted("a"))
			<-g.confirmEntered
			close(g.confirmRelease)
			b.scm.send(scmStop)
			b.scm.expect(t, statusStopPending(defaultGrace))
			b.ended(t, 0, nil)
			checkCount(t, "Confirm", &g.confirms, 1)
		})
	})
}

// confirmFunc is a fakeGuard whose Confirm calls confirm.
type confirmFunc struct {
	*fakeGuard
	confirm func(ctx context.Context) error
}

func (g confirmFunc) Confirm(ctx context.Context) error {
	g.confirms.Add(1)
	return g.confirm(ctx)
}

func TestUseUpdateGuardAStopEndsAConfirmStillRunning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clock := newManualClock()
		logs, logger := newCapture()
		h, a := newTestHost(t, host.WithClock(clock), host.WithLogger(logger)), newHosted("a")
		h.Add(a)
		UseUpdateGuard(h, confirmFunc{newFakeGuard(nil), func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }})
		r := runHost(t, h)
		synctest.Wait()
		r.cancel()
		synctest.Wait()
		clock.Advance(updateStopMargin - 1)
		synctest.Wait()
		a.checkCalls(t, "start")
		clock.Advance(1)
		r.check(t, nil)
		a.checkCalls(t, "start", "stop")
		checkGuardRecord(t, guardRecords(logs), slog.LevelError, msgUpdateConfirmFailed, context.Canceled)
	})
}

func TestUseUpdateGuardAConfirmThatIgnoresItsContextIsAbandonedAtTheEndOfTheGracePeriod(t *testing.T) {
	for name, grace := range map[string]time.Duration{
		"after the margin": 2 * updateStopMargin, "before the margin": updateStopMargin / 2,
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				clock, release := newManualClock(), make(chan struct{})
				var confirmCtx context.Context
				h, a := newTestHost(t, host.WithClock(clock), host.WithGrace(grace)), newHosted("a")
				h.Add(a)
				UseUpdateGuard(h, confirmFunc{newFakeGuard(nil), func(ctx context.Context) error {
					confirmCtx = ctx
					<-release
					return nil
				}})
				r := runHost(t, h)
				synctest.Wait()
				r.cancel()
				synctest.Wait()
				if err := confirmCtx.Err(); err != nil {
					t.Errorf("context of Confirm as the stop begins = %v, want it live", err)
				}
				clock.Advance(grace)
				r.check(t, host.ErrStopTimeout)
				synctest.Wait()
				if confirmCtx.Err() == nil {
					t.Error("context of Confirm is live after the grace period")
				}
				a.checkCalls(t, "start", "stop")
				close(release)
			})
		})
	}
}

func TestUseUpdateGuardConfirmsAHostThatStopsOnceReady(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g, h := newFakeGuard(nil), newTestHost(t, host.WithClock(newManualClock()))
		h.Add(host.NewTask("task", func(context.Context) error { return nil }))
		UseUpdateGuard(h, confirmFunc{g, func(ctx context.Context) error {
			if err := ctx.Err(); err != nil {
				t.Errorf("context of Confirm = %v, want it live", err)
			}
			return nil
		}})
		runHost(t, h).check(t, nil)
		checkCount(t, "Confirm", &g.confirms, 1)
	})
}

func TestTheUpdateConfirmCompanionPrefersReadinessToAStop(t *testing.T) {
	stopped, cancel := context.WithCancel(t.Context())
	cancel()
	// A select picks at random among the channels that are ready, so one round proves nothing.
	const rounds = 50
	for name, want := range map[string]int32{"ready": rounds, "not ready": 0} {
		t.Run(name, func(t *testing.T) {
			g := newFakeGuard(nil)
			for range rounds {
				c := newConfirmCompanion(newTestHost(t), g)
				if want > 0 {
					c.Observe(stopped, host.Event{Kind: host.EventReady})
				}
				if err := c.watch(stopped, func(host.Status) {}); err != nil {
					t.Errorf("watch = %v, want nil", err)
				}
			}
			checkCount(t, "Confirm", &g.confirms, want)
		})
	}
}

func TestUseUpdateGuardAPanicInConfirmIsLoggedAndTheRunGoesOn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		logs, logger := newCapture()
		h, a := newTestHost(t, host.WithLogger(logger)), newHosted("a")
		h.Add(a)
		UseUpdateGuard(h, confirmFunc{newFakeGuard(nil), func(context.Context) error { panic("oops") }})
		r := runHost(t, h)
		synctest.Wait()
		a.checkCalls(t, "start")
		records := recordsNamed(logs, msgMemberPanicked)
		if len(records) != 1 || records[0].level != slog.LevelError || records[0].attrs["member"].String() != "update-confirm" {
			t.Fatalf("panic records = %v, want one at Error for update-confirm", records)
		}
		var p *host.PanicError
		if err := errAttr(records[0].attrs["err"]); !errors.As(err, &p) || p.Value != "oops" {
			t.Errorf("err = %v, want the panic of Confirm", err)
		}
		r.cancel()
		r.check(t, nil)
	})
}

func TestUseUpdateGuardARollbackUnderTheWindowsServiceExitsWithTheRestartCode(t *testing.T) {
	inSCMBubble(t, func(t *testing.T, b *scmBench) {
		g, a := newFakeGuard(nil), newHosted("a")
		g.rolledBack = true
		UseUpdateGuard(b.h, g)
		b.start(t, a)
		b.scm.expect(t, statusStartPending())
		b.scm.expect(t, statusStopPending(defaultGrace))
		b.ended(t, WindowsRestartExitCode, ErrRestartRequired)
		a.checkCalls(t)
	})
}

func TestUseUpdateGuardBootsWhileSIGHUPIsTaken(t *testing.T) {
	for name, rolledBack := range map[string]bool{"booted": false, "rolled back": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var loads atomic.Int32
				b, g := newReloadBench(t, counted(&loads, 7)), newFakeGuard(nil)
				g.rolledBack = rolledBack
				UseUpdateGuard(b.h, checkedGuard{g, func() {
					if len(b.subscribed) != 1 || len(b.unsubscribed) != 0 {
						t.Errorf("in Boot: %d subscriptions, %d cancelled, want one held", len(b.subscribed), len(b.unsubscribed))
					}
					hangup(subscription{ch: b.c.hangup})
				}})
				a := newHosted("a")
				b.start(t, a)
				checkCount(t, "Boot", &g.boots, 1)
				if rolledBack {
					if err := b.wait(t); !RestartRequested(err) {
						t.Errorf("Run = %v, want a requested restart", err)
					}
					a.checkCalls(t)
					checkCount(t, "load", &loads, 0)
				} else {
					checkCount(t, "load", &loads, 1)
					b.cancel()
					b.check(t, nil)
				}
				if len(b.subscribed) != 1 || len(b.unsubscribed) != 1 {
					t.Errorf("%d subscriptions, %d cancelled, want one of each", len(b.subscribed), len(b.unsubscribed))
				}
			})
		})
	}
}

func TestUseUpdateGuardANilGuardIsAStartFailure(t *testing.T) {
	h, a := newTestHost(t), newHosted("a")
	h.Add(a)
	UseUpdateGuard(h, nil)
	if err := runHost(t, h).wait(t); err == nil {
		t.Error("Run = nil, want the nil guard")
	}
	a.checkCalls(t)
}

func TestTheUpdateGuardCompanionBootsNothingOnceStopped(t *testing.T) {
	g, h := newFakeGuard(nil), newTestHost(t)
	UseUpdateGuard(h, g)
	boot := h.Members()[0]
	if err := boot.Stop(t.Context()); err != nil {
		t.Errorf("Stop = %v, want nil", err)
	}
	if err := boot.Start(t.Context()); !errors.Is(err, context.Canceled) {
		t.Errorf("Start = %v, want one wrapping %v", err, context.Canceled)
	}
	checkCount(t, "Boot", &g.boots, 0)
	// A Start that is refused holds nothing that a later call waits for.
	stopped := make(chan error, 1)
	go func() { stopped <- boot.Stop(t.Context()) }()
	select {
	case err := <-stopped:
		if err != nil {
			t.Errorf("Stop after a refused Start = %v, want nil", err)
		}
	case <-time.After(time.Minute):
		t.Fatal("Stop after a refused Start did not return")
	}
}

func TestTheUpdateGuardCompanionBootsNothingOnceTheHostIsStopping(t *testing.T) {
	g, h := newFakeGuard(nil), newTestHost(t)
	UseUpdateGuard(h, g)
	boot := h.Members()[0]
	boot.(host.Observer).Observe(t.Context(), host.Event{Kind: host.EventStopping})
	boot.(host.Observer).Observe(t.Context(), host.Event{Kind: host.EventMemberStopping, Member: boot.Name()})
	if err := boot.Start(t.Context()); !errors.Is(err, context.Canceled) {
		t.Errorf("Start = %v, want one wrapping %v", err, context.Canceled)
	}
	checkCount(t, "Boot", &g.boots, 0)
}

func TestUseUpdateGuardARunningBootHoldsTheLockAndRunPastTheGracePeriod(t *testing.T) {
	bootErr := errors.New("boot failed")
	tests := map[string]struct {
		rolledBack bool
		panics     bool
		stop       func(r *hostRun, clock *manualClock, h *host.Host)
		want       error // nil when what Run returns depends on how soon Start returns after Boot
	}{
		"start timeout": {
			rolledBack: true,
			stop:       func(_ *hostRun, clock *manualClock, h *host.Host) { clock.Advance(h.StartTimeout()) },
			want:       host.ErrStartTimeout,
		},
		"cancelled": {stop: func(r *hostRun, _ *manualClock, _ *host.Host) { r.cancel() }},
		"panic":     {panics: true, stop: func(r *hostRun, _ *manualClock, _ *host.Host) { r.cancel() }},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				opts, clock, release := paths.Options{RuntimeDir: t.TempDir()}, newManualClock(), make(chan struct{})
				g, a, observed := newFakeGuard(nil), newHosted("a"), &hostEvents{}
				g.rolledBack, g.bootErr = tt.rolledBack, bootErr
				h := newTestHost(t, host.WithClock(clock), host.WithObserver(observed))
				h.Add(a)
				UseUpdateGuard(h, checkedGuard{g, func() {
					<-release
					if tt.panics {
						panic("oops")
					}
				}})
				UseInstanceLock(h, lockIdentity(), opts)
				r := runHost(t, h)
				synctest.Wait()
				tt.stop(r, clock, h)
				synctest.Wait()
				clock.Advance(h.Grace())
				synctest.Wait()
				checkHeldIn(t, opts, "in a Boot past the grace period")
				checkOrder(t, "stop", observed.stops(), []string{"update-guard"})
				if len(r.result) != 0 {
					t.Error("Run returned while Boot was running")
				}
				close(release)
				if err := r.wait(t); err == nil || tt.want != nil && !errors.Is(err, tt.want) {
					t.Errorf("Run = %v, want an error matching %v", err, tt.want)
				}
				// Past the grace period the Host does not wait for the Stop that releases the lock.
				synctest.Wait()
				checkFree(t, opts)
				a.checkCalls(t)
			})
		})
	}
}

func TestTheUpdateGuardCompanionIgnoresANamesakeStoppedBeforeTheHost(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g, h, release := newFakeGuard(nil), newTestHost(t), make(chan struct{})
		UseUpdateGuard(h, checkedGuard{g, func() { <-release }})
		boot := h.Members()[0]
		namesake := host.Event{Kind: host.EventMemberStopping, Member: boot.Name()}
		boot.(host.Observer).Observe(t.Context(), namesake) // must not keep Boot from beginning
		started := make(chan error, 1)
		go func() { started <- boot.Start(t.Context()) }()
		synctest.Wait()
		boot.(host.Observer).Observe(t.Context(), namesake) // must not wait for Boot
		close(release)
		if err := <-started; err != nil {
			t.Errorf("Start = %v, want nil", err)
		}
		checkCount(t, "Boot", &g.boots, 1)
		if err := boot.Stop(t.Context()); err != nil {
			t.Errorf("Stop = %v, want nil", err)
		}
	})
}

// checkedGuard is a fakeGuard whose Boot first calls check, for a test to look at what is held then.
type checkedGuard struct {
	*fakeGuard
	check func()
}

func (g checkedGuard) Boot(ctx context.Context) (bool, error) {
	g.check()
	return g.fakeGuard.Boot(ctx)
}

// useAll adds every companion but that of UseWindowsService to h, those that start first last.
func useAll(h *host.Host, g UpdateGuard, registry *health.Health, opts paths.Options) {
	UseSystemd(h)
	UseHealth(h, registry)
	UseReload(h, seven)
	UseUpdateGuard(h, g)
	UseInstanceLock(h, lockIdentity(), opts)
}

func TestCompanionsAddedInAnyOrderStartInTheirs(t *testing.T) {
	path, conn := sdNotifySocket(t)
	opts, registry, observed := paths.Options{RuntimeDir: t.TempDir()}, health.New(), &hostEvents{}
	g := newFakeGuard(nil)
	g.holdConfirm = true
	h := newTestHost(t, host.WithLookupEnv(sdEnv{"NOTIFY_SOCKET": path}.lookup), host.WithObserver(observed))
	h.Add(newHosted("a"))
	useAll(h, checkedGuard{g, func() { checkHeldIn(t, opts, "in Boot") }}, registry, opts)
	r := runHost(t, h)
	<-g.confirmEntered
	sdReceive(t, conn, systemd.Ready)
	if snap := registry.Snapshot(t.Context()); !snap.Ready {
		t.Errorf("health in Confirm = %+v, want ready", snap)
	}
	close(g.confirmRelease)
	r.cancel()
	r.check(t, nil)
	sdReceive(t, conn, systemd.Stopping)
	var started []string
	for _, e := range observed.of(host.EventMemberStarted) {
		started = append(started, e.Member)
	}
	order := []string{"instance-lock", "reload", "reload-halt", "update-guard", "health", "systemd", "a", "update-confirm"}
	checkOrder(t, "start", started, order)
	slices.Reverse(order)
	checkOrder(t, "stop", observed.stops(), order)
	checkFree(t, opts)
}

func TestCompanionsDoNothingWhileTheInstanceLockIsHeld(t *testing.T) {
	path, conn := sdSocket(t)
	opts := paths.Options{RuntimeDir: t.TempDir()}
	holder, err := AcquireInstance(lockIdentity(), opts)
	if err != nil {
		t.Fatalf("AcquireInstance: %v", err)
	}
	defer holder.Release()
	g, a := newFakeGuard(nil), newHosted("a")
	h := newTestHost(t, host.WithLookupEnv(sdEnv{"NOTIFY_SOCKET": path}.lookup))
	h.Add(a)
	useAll(h, g, health.New(), opts)
	runHost(t, h).check(t, ErrAlreadyRunning)
	checkCount(t, "Boot", &g.boots, 0)
	checkCount(t, "Confirm", &g.confirms, 0)
	a.checkCalls(t)
	sdSilent(t, conn)
}

func TestUseUpdateGuardConfirmsOnceEveryMemberRuns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g, h := newFakeGuard(nil), newTestHost(t)
		db, cache := newReporting("db"), newReporting("cache")
		h.Add(host.NewGroup("group", db), cache, host.NewTask("task", func(context.Context) error { return nil }))
		UseUpdateGuard(h, g)
		r := runHost(t, h)
		db.report <- host.Waiting("the database is down")
		cache.report <- host.Waiting("the cache is down")
		cache.report <- host.Running()
		synctest.Wait()
		checkCount(t, "Confirm while a member waits", &g.confirms, 0)
		db.report <- host.Running()
		synctest.Wait()
		checkCount(t, "Confirm", &g.confirms, 1)
		// A later wait changes nothing about an update that has been judged.
		db.report <- host.Waiting("the database is down again")
		db.report <- host.Running()
		synctest.Wait()
		checkCount(t, "Confirm", &g.confirms, 1)
		r.cancel()
		r.check(t, nil)
		checkCount(t, "UncountBoot", &g.uncounts, 0)
	})
}

func TestUseUpdateGuardNeverConfirmsOnceAMemberFailed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		boom := errors.New("boom")
		g, h := newFakeGuard(nil), newTestHost(t, host.WithPanicPolicy(host.PanicIsolate))
		db, bad := newReporting("db"), newReporting("bad")
		h.Add(db, bad)
		UseUpdateGuard(h, g)
		r := runHost(t, h)
		db.report <- host.Waiting("the database is down")
		bad.report <- host.Running()
		bad.fail <- &host.PanicError{Member: "bad", Value: boom}
		synctest.Wait()
		db.report <- host.Running()
		synctest.Wait()
		db.report <- host.Waiting("the database is down again")
		r.cancel()
		r.check(t, boom)
		checkCount(t, "Confirm", &g.confirms, 0)
		checkCount(t, "UncountBoot", &g.uncounts, 0)
	})
}

func TestUseUpdateGuardTakesTheAttemptBackOnlyWhenAStopEndsAWait(t *testing.T) {
	boom := errors.New("boom")
	for name, tt := range map[string]struct {
		end  func(r *hostRun, h *host.Host, db *reporting, _ *host.Group)
		want error
		n    int32
	}{
		"cancelled":           {end: func(r *hostRun, _ *host.Host, _ *reporting, _ *host.Group) { r.cancel() }, n: 1},
		"asked for a stop":    {end: func(_ *hostRun, _ *host.Host, db *reporting, _ *host.Group) { db.fail <- host.ErrStop }, n: 1},
		"gave up":             {end: func(_ *hostRun, _ *host.Host, db *reporting, _ *host.Group) { db.fail <- boom }, want: boom},
		"failed by the build": {end: func(_ *hostRun, h *host.Host, _ *reporting, _ *host.Group) { h.Add(newHosted("late")) }, want: host.ErrLateAdd},
		"failed by a group of the build": {end: func(_ *hostRun, _ *host.Host, _ *reporting, done *host.Group) {
			done.Add(newHosted("late"))
		}, want: host.ErrGroupStarted},
		"runs": {end: func(r *hostRun, _ *host.Host, db *reporting, _ *host.Group) {
			db.report <- host.Running()
			synctest.Wait()
			r.cancel()
		}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				g, h, db := newFakeGuard(nil), newTestHost(t), newReporting("db")
				done := host.NewGroup("done", host.NewTask("task", func(context.Context) error { return nil }))
				h.Add(db, done)
				UseUpdateGuard(h, g)
				r := runHost(t, h)
				db.report <- host.Waiting("the database is down")
				synctest.Wait()
				tt.end(r, h, db, done)
				r.check(t, tt.want)
				checkCount(t, "UncountBoot", &g.uncounts, tt.n)
			})
		})
	}
}

func TestUseUpdateGuardTakesTheAttemptBackWhenAStopComesWhileALaterMemberStarts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g, h, db, slow := newFakeGuard(nil), newTestHost(t), newReporting("db"), newReporting("slow")
		h.Add(db, slow)
		UseUpdateGuard(h, g)
		r := runHost(t, h)
		db.report <- host.Waiting("the database is down")
		synctest.Wait()
		r.cancel()
		r.check(t, nil)
		checkCount(t, "UncountBoot", &g.uncounts, 1)
		checkCount(t, "Confirm", &g.confirms, 0)
	})
}

func TestUseUpdateGuardARequestedRestartDuringAWaitIsNoFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g, h, db, reload := newFakeGuard(nil), newTestHost(t), newReporting("db"), newReporting("reload")
		h.Add(db, reload)
		UseUpdateGuard(h, g)
		r := runHost(t, h)
		db.report <- host.Waiting("the database is down")
		reload.report <- host.Running()
		synctest.Wait()
		reload.fail <- ErrRestartRequired
		r.check(t, ErrRestartRequired)
		checkCount(t, "UncountBoot", &g.uncounts, 1)
	})
}

func TestUseUpdateGuardTakesBackTheAttemptOfABootTheStopFindsRunning(t *testing.T) {
	for name, tt := range map[string]struct {
		bootErr error
		n       int32
	}{"counted": {n: 1}, "not counted": {bootErr: errors.New("boom")}} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				g, release, h := newFakeGuard(nil), make(chan struct{}), newTestHost(t)
				g.bootErr = tt.bootErr
				h.Add(host.NewService("db", func(ctx context.Context, report func(host.Status)) error {
					report(host.Waiting("the database is down"))
					<-ctx.Done()
					return nil
				}, host.WithOrder(host.OrderFirst)))
				UseUpdateGuard(h, checkedGuard{g, func() { <-release }})
				r := runHost(t, h)
				synctest.Wait()
				r.cancel()
				synctest.Wait()
				checkCount(t, "UncountBoot before Boot returned", &g.uncounts, 0)
				close(release)
				_ = r.wait(t)
				checkCount(t, "UncountBoot", &g.uncounts, tt.n)
			})
		})
	}
}

// uncountFunc is a fakeGuard whose UncountBoot calls uncount.
type uncountFunc struct {
	*fakeGuard
	uncount func(ctx context.Context) error
}

func (g uncountFunc) UncountBoot(ctx context.Context) error { return g.uncount(ctx) }

// waitingHost returns a Host with UseUpdateGuard of a guard whose UncountBoot is uncount, run up to
// where its one member waits.
func waitingHost(t *testing.T, uncount func(context.Context) error, configure func(*host.Host), opts ...host.Option) *hostRun {
	t.Helper()
	h, db := newTestHost(t, opts...), newReporting("db")
	h.Add(db)
	configure(h)
	UseUpdateGuard(h, uncountFunc{newFakeGuard(nil), uncount})
	r := runHost(t, h)
	db.report <- host.Waiting("the database is down")
	synctest.Wait()
	return r
}

func TestUseUpdateGuardAProblemTakingTheAttemptBackIsLogged(t *testing.T) {
	boom := errors.New("boom")
	t.Run("error", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			logs, logger := newCapture()
			r := waitingHost(t, func(context.Context) error { return boom }, func(*host.Host) {}, host.WithLogger(logger))
			r.cancel()
			r.check(t, nil)
			checkGuardRecord(t, guardRecords(logs), slog.LevelError, msgUpdateUncountFailed, boom)
		})
	})
	t.Run("panic", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			logs, logger := newCapture()
			r := waitingHost(t, func(context.Context) error { panic(boom) }, func(*host.Host) {}, host.WithLogger(logger))
			r.cancel()
			r.check(t, nil)
			records := recordsNamed(logs, msgMemberPanicked)
			if len(records) != 1 || records[0].level != slog.LevelError || records[0].attrs["member"].String() != "update-guard" {
				t.Errorf("panic records = %v, want one at Error for update-guard", records)
			}
		})
	})
}

func TestUseUpdateGuardKeepsTheLockWhileTheAttemptIsTakenBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clock, release, opts := newManualClock(), make(chan struct{}), paths.Options{RuntimeDir: t.TempDir()}
		var uncountCtx context.Context
		r := waitingHost(t, func(ctx context.Context) error {
			uncountCtx = ctx
			<-release
			return nil
		}, func(h *host.Host) { UseInstanceLock(h, lockIdentity(), opts) }, host.WithClock(clock))
		r.cancel()
		synctest.Wait()
		clock.Advance(updateStopMargin - 1)
		if err := uncountCtx.Err(); err != nil {
			t.Errorf("context of UncountBoot within the margin = %v, want it live", err)
		}
		clock.Advance(1)
		if uncountCtx.Err() == nil {
			t.Error("context of UncountBoot is live after the margin")
		}
		// Not even the end of the grace period releases the lock under a guard that ignores its context.
		clock.Advance(defaultGrace)
		synctest.Wait()
		checkHeldIn(t, opts, "UncountBoot")
		close(release)
		_ = r.wait(t)
		// Past the grace period the Host does not wait for the Stop that releases the lock.
		synctest.Wait()
		checkFree(t, opts)
	})
}
