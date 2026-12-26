package daemon

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"go.vipengele.org/cli/spec/paths"
	"go.vipengele.org/commons/execctx"
	"go.vipengele.org/commons/logging"
	"go.vipengele.org/daemon/systemd"
	"go.vipengele.org/host"
	"go.vipengele.org/httpserver/health"
)

// readiness is an Observer that closes itself at host.EventReady. Given to WithObserver, it is told
// before the members are.
type readiness chan struct{}

func (r readiness) Observe(_ context.Context, e host.Event) {
	if e.Kind == host.EventReady {
		close(r)
	}
}

// systemdHost returns a Host with UseSystemd that reads env.
func systemdHost(t *testing.T, env sdEnv, opts ...host.Option) *host.Host {
	t.Helper()
	h := newTestHost(t, append([]host.Option{host.WithLookupEnv(env.lookup)}, opts...)...)
	UseSystemd(h)
	return h
}

func TestUseSystemdSendsReadyOnceAllHaveStartedAndStoppingBeforeAnyStop(t *testing.T) {
	path, conn := sdNotifySocket(t)
	h := systemdHost(t, sdEnv{"NOTIFY_SOCKET": path})
	a := newHosted("a")
	starting, started := make(chan struct{}), make(chan struct{})
	a.onStart = func(context.Context) error { close(starting); <-started; return nil }
	stopping, release := a.holdStop()
	h.Add(a)

	r := runHost(t, h)
	<-starting
	sdSilent(t, conn)
	close(started)
	sdReceive(t, conn, systemd.Ready)
	sdSilent(t, conn)
	r.cancel()
	<-stopping
	sdReceive(t, conn, systemd.Stopping)
	close(release)
	r.check(t, nil)
	a.checkCalls(t, "start", "stop")
	sdSilent(t, conn)
}

func TestUseSystemdIsNotReadyWhileATaskHoldsABatch(t *testing.T) {
	path, conn := sdNotifySocket(t)
	h := systemdHost(t, sdEnv{"NOTIFY_SOCKET": path})
	added, finish := make(chan struct{}), make(chan struct{})
	served := newHosted("served")
	starting, started := make(chan struct{}), make(chan struct{})
	served.onStart = func(context.Context) error { close(starting); <-started; return nil }
	h.Add(host.NewTask("handler", func(context.Context) error {
		h.Add(served)
		close(added)
		<-finish
		return nil
	}))

	r := runHost(t, h)
	<-added
	sdSilent(t, conn)
	close(finish)
	<-starting
	sdSilent(t, conn)
	close(started)
	sdReceive(t, conn, systemd.Ready)
	served.checkCalls(t, "start")
	r.cancel()
	r.check(t, nil)
	sdReceive(t, conn, systemd.Stopping)
	sdSilent(t, conn)
}

func TestUseSystemdSendsStoppingAloneWhenAStartFails(t *testing.T) {
	path, conn := sdNotifySocket(t)
	boom := errors.New("boom")
	h := systemdHost(t, sdEnv{"NOTIFY_SOCKET": path})
	a := newHosted("a")
	a.onStart = func(context.Context) error { return boom }
	h.Add(a)
	runHost(t, h).check(t, boom)
	sdReceive(t, conn, systemd.Stopping)
	sdSilent(t, conn)
}

func TestUseSystemdSendsNothingWhenTheInstanceLockIsHeld(t *testing.T) {
	path, conn := sdSocket(t)
	opts := paths.Options{RuntimeDir: t.TempDir()}
	holder, err := AcquireInstance(lockIdentity(), opts)
	if err != nil {
		t.Fatalf("AcquireInstance: %v", err)
	}
	defer holder.Release()

	h := systemdHost(t, sdEnv{"NOTIFY_SOCKET": path})
	a := newHosted("a")
	h.Add(a)
	UseInstanceLock(h, lockIdentity(), opts)
	runHost(t, h).check(t, ErrAlreadyRunning)
	a.checkCalls(t)
	sdSilent(t, conn)
}

func TestUseSystemdWatchdogPingsEveryHalfIntervalUntilStopping(t *testing.T) {
	path, conn := sdNotifySocket(t)
	clock := newManualClock()
	ready := make(readiness)
	h := systemdHost(t, sdEnv{"NOTIFY_SOCKET": path, "WATCHDOG_USEC": "2000000"}, host.WithClock(clock))
	a := newHosted("a")
	stopping, release := a.holdStop()
	// After the companion, so that it is told of EventReady once the watchdog is armed.
	h.Add(a, observingMember{newHosted("ready"), ready})

	r := runHost(t, h)
	sdReceive(t, conn, systemd.Ready)
	<-ready
	clock.Advance(0)
	sdReceive(t, conn, systemd.Watchdog)
	clock.Advance(time.Second - time.Millisecond)
	sdSilent(t, conn)
	clock.Advance(time.Millisecond)
	sdReceive(t, conn, systemd.Watchdog)
	sdSilent(t, conn)

	r.cancel()
	<-stopping
	sdReceive(t, conn, systemd.Stopping)
	if n := clock.pending(); n != 1 {
		t.Errorf("%d timers pending once stopping, want the grace period's alone", n)
	}
	clock.Advance(time.Second)
	sdSilent(t, conn)
	close(release)
	r.check(t, nil)
	awaitNoTimers(t, clock)
}

// observingMember is a member that receives Events.
type observingMember struct {
	*hosted
	host.Observer
}

func TestUseSystemdSendsNothingOutsideSystemd(t *testing.T) {
	_, conn := sdSocket(t)
	clock := newManualClock()
	capture, logger := newCapture()
	ready := make(readiness)
	h := systemdHost(t, sdEnv{"WATCHDOG_USEC": "2000000"}, host.WithClock(clock), host.WithLogger(logger))
	h.Add(observingMember{newHosted("ready"), ready})
	r := runHost(t, h)
	<-ready
	clock.Advance(time.Second)
	r.cancel()
	r.check(t, nil)
	sdSilent(t, conn)
	if got := systemdRecords(capture); len(got) != 0 {
		t.Errorf("systemd records = %v, want none", got)
	}
}

func TestUseSystemdLogsWhatItCannotDoAndFailsNothing(t *testing.T) {
	tests := []struct {
		name     string
		watchdog string
		breakIt  func(*testing.T, *net.UnixConn)
		want     []string
	}{
		{
			name: "socket gone",
			breakIt: func(t *testing.T, conn *net.UnixConn) {
				if err := conn.Close(); err != nil {
					t.Fatal(err)
				}
			},
			want: []string{msgNotifyFailed, msgNotifyFailed},
		},
		{
			name: "malformed watchdog", watchdog: "soon",
			breakIt: func(*testing.T, *net.UnixConn) {},
			want:    []string{msgWatchdogDisabled},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path, conn := sdNotifySocket(t)
			tt.breakIt(t, conn)
			capture, logger := newCapture()
			env := sdEnv{"NOTIFY_SOCKET": path, "WATCHDOG_USEC": tt.watchdog}
			// The logger of the logging step, not the one the Host is built with, gets the records.
			h := systemdHost(t, env, host.WithLogger(logging.Discard()))
			h.ConfigureLogging(func(*host.Host) (*logging.Logger, error) { return logger, nil })
			ready := make(readiness)
			h.Add(observingMember{newHosted("ready"), ready})
			r := runHost(t, h)
			<-ready
			r.cancel()
			r.check(t, nil)
			records := systemdRecords(capture)
			if len(records) != len(tt.want) {
				t.Fatalf("systemd records = %v, want %v", records, tt.want)
			}
			for i, msg := range tt.want {
				checkSystemdWarning(t, records[i:i+1], msg)
			}
			if tt.watchdog == "" {
				for i, state := range []string{systemd.Ready, systemd.Stopping} {
					if got := records[i].attrs["state"].String(); got != state {
						t.Errorf("record %d state = %q, want %q", i, got, state)
					}
				}
			}
		})
	}
}

func TestUseSystemdWatchdogChecksAndPingFailureCarryTheExecutionNode(t *testing.T) {
	path, conn := sdNotifySocket(t)
	clock, registry, ready := newManualClock(), health.New(), make(readiness)
	capture, logger := newCapture()
	checkID := make(chan string, 1)
	err := registry.Add("heart", func(ctx context.Context) error {
		select {
		case checkID <- execctx.ID(ctx):
		default:
		}
		return nil
	}, health.Liveness)
	if err != nil {
		t.Fatal(err)
	}
	env := sdEnv{"NOTIFY_SOCKET": path, "WATCHDOG_USEC": "2000000"}
	h := systemdHost(t, env, host.WithClock(clock), host.WithLogger(logger))
	UseHealth(h, registry)
	a, startID := newHosted("a"), make(chan string, 1)
	a.onStart = func(ctx context.Context) error { startID <- execctx.ID(ctx); return nil }
	h.Add(a, observingMember{newHosted("ready"), ready})
	r := runHost(t, h)
	sdReceive(t, conn, systemd.Ready)
	<-ready
	id := <-startID
	if id == "" {
		t.Fatal("Start context holds no execution context")
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}

	clock.Advance(0)
	select {
	case got := <-checkID:
		if got != id {
			t.Errorf("liveness check context ID = %q, want %q", got, id)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("liveness check not called within 5s of the tick")
	}
	var failed []logged
	for range 500 {
		if failed = systemdRecords(capture); len(failed) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	checkSystemdWarning(t, failed, msgNotifyFailed)
	if got := failed[0].execID; got != id {
		t.Errorf("ping failure logged under ID %q, want %q", got, id)
	}

	r.cancel()
	r.check(t, nil)
}

func TestUseSystemdSendsReadyWhileAMemberWaits(t *testing.T) {
	path, conn := sdNotifySocket(t)
	h, db := systemdHost(t, sdEnv{"NOTIFY_SOCKET": path}), newReporting("db")
	h.Add(db)
	r := runHost(t, h)
	db.report <- host.Waiting("the database is down")
	sdReceive(t, conn, systemd.Ready)
	r.cancel()
	r.check(t, nil)
}
