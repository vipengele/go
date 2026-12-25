package daemon

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"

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
	order := []string{"instance-lock", "reload", "update-guard", "health", "systemd", "a", "update-confirm"}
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
