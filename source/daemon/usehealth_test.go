package daemon

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"go.vipengele.org/cli/spec/paths"
	"go.vipengele.org/daemon/systemd"
	"go.vipengele.org/host"
	"go.vipengele.org/httpserver/health"
)

// checkingMember is a member that is a HealthChecker. CheckHealth counts its calls and returns
// healthErr, or panics with panicWith when it is set.
type checkingMember struct {
	*hosted
	checks    atomic.Int32
	healthErr error
	panicWith any

	// onErr, when set, is called by Err.
	onErr func()
}

func newCheckingMember(name string) *checkingMember { return &checkingMember{hosted: newHosted(name)} }

func (m *checkingMember) CheckHealth(context.Context) error {
	m.checks.Add(1)
	if m.panicWith != nil {
		panic(m.panicWith)
	}
	return m.healthErr
}

func (m *checkingMember) Err() error {
	if m.onErr != nil {
		m.onErr()
	}
	return m.hosted.Err()
}

// healthHost returns a Host with UseHealth and the Health it reports in.
func healthHost(t *testing.T, opts ...host.Option) (*host.Host, *health.Health) {
	t.Helper()
	h, registry := newTestHost(t, opts...), health.New()
	UseHealth(h, registry)
	return h, registry
}

// The state of a Health with the checks of UseHealth alone, or with the one of a member called "b".
func healthOK() wantHealth {
	return wantHealth{health.StateOK, map[string]string{"supervisor.live": "", "supervisor.ready": "", "b": ""}}
}

func healthNotReady(ready, b string) wantHealth {
	return wantHealth{health.StateUnready, map[string]string{
		"supervisor.live": "", "supervisor.ready": ready, "b": `runner "b" is not running: ` + b,
	}}
}

func healthStopped() wantHealth {
	return wantHealth{health.StateDown, map[string]string{
		"supervisor.live": "supervisor has stopped", "supervisor.ready": "supervisor has stopped",
		"b": `runner "b" is not running: supervisor has stopped`,
	}}
}

func TestUseHealthFollowsTheRunFromStartToReturn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, registry := healthHost(t)
		notStarted := "supervisor has not started"
		checkHealth(t, "before Run", registry, wantHealth{health.StateDown, map[string]string{
			"supervisor.live": notStarted, "supervisor.ready": notStarted,
		}})
		a, b, started := newHosted("a"), newCheckingMember("b"), make(chan struct{})
		b.onStart = func(context.Context) error { <-started; return nil }
		stopping, release := a.holdStop()
		// Members of a Group have checks too, and a that is no HealthChecker has none.
		h.Add(a, host.NewGroup("group", b))
		r := runHost(t, h)
		synctest.Wait()
		checkHealth(t, "starting", registry, healthNotReady(`supervisor is starting runner "group"`, "starting"))
		checkCount(t, "CheckHealth", &b.checks, 0)

		close(started)
		synctest.Wait()
		checkHealth(t, "running", registry, healthOK())
		checkCount(t, "CheckHealth", &b.checks, 1)
		kinds := map[string]health.Kind{"supervisor.live": health.Liveness, "supervisor.ready": health.Readiness, "b": health.Readiness}
		for _, c := range registry.Snapshot(t.Context()).Checks {
			if !slices.Equal(c.Kinds, []health.Kind{kinds[c.Name]}) {
				t.Errorf("check %q kinds = %v, want %v alone", c.Name, c.Kinds, kinds[c.Name])
			}
		}

		r.cancel()
		<-stopping
		checkHealth(t, "stopping", registry, healthNotReady("supervisor is stopping", "supervisor is stopping"))
		close(release)
		r.check(t, nil)
		checkHealth(t, "returned", registry, healthStopped())
		checkCount(t, "CheckHealth", &b.checks, 2)
	})
}

func TestUseHealthCallsNoCheckHealthBeforeStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, registry := healthHost(t)
		a, started, b := newHosted("a"), make(chan struct{}), newCheckingMember("b")
		a.onStart = func(context.Context) error { <-started; return nil }
		h.Add(a, b)
		r := runHost(t, h)
		synctest.Wait()
		checkHealth(t, "starting", registry, healthNotReady(`supervisor is starting runner "a"`, "not started"))
		close(started)
		synctest.Wait()
		checkHealth(t, "running", registry, healthOK())
		r.cancel()
		r.check(t, nil)
	})
}

func TestUseHealthStaysReadyThroughAReloadRoundAndAReloadFailureEndsTheRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cause := errors.New("cannot apply")
		bench, registry := newReloadBench(t, seven), health.New()
		UseHealth(bench.h, registry)
		a, reloads := newReloadMember("a", &reloadLog[int]{}), make(chan error)
		a.onReload = func(context.Context) error { return <-reloads }
		bench.start(t, a, newCheckingMember("b"))
		bench.hangup()
		checkHealth(t, "reloading", registry, healthOK())
		reloads <- nil
		bench.hangup()
		bench.running(t)
		reloads <- cause
		bench.check(t, cause)
		checkHealth(t, "returned", registry, healthStopped())
	})
}

func TestUseHealthAnIsolatedPanicIsUnreadyButLive(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, registry := healthHost(t, host.WithPanicPolicy(host.PanicIsolate))
		b := newCheckingMember("b")
		h.Add(newHosted("a"), b)
		r := runHost(t, h)
		synctest.Wait()
		b.exit(&host.PanicError{Member: "b", Value: "boom"})
		synctest.Wait()
		isolated := "exited with a panic and is isolated"
		checkHealth(t, "isolated", registry, healthNotReady(`runner "b" `+isolated, isolated))
		checkCount(t, "CheckHealth", &b.checks, 0)
		r.cancel()
		var pe *host.PanicError
		if err := r.wait(t); !errors.As(err, &pe) {
			t.Errorf("Run = %v, want the isolated panic", err)
		}
	})
}

func TestUseHealthAMemberThatExitedIsNotReadyBeforeTheHostDealsWithIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, registry := healthHost(t)
		b, dealt := newCheckingMember("b"), make(chan struct{})
		b.onErr = func() { <-dealt }
		h.Add(b)
		r := runHost(t, h)
		synctest.Wait()
		b.exit(nil)
		synctest.Wait()
		checkHealth(t, "exited", registry, healthNotReady(`runner "b" exited`, "exited"))
		close(dealt)
		r.check(t, host.ErrServiceExited)
		checkCount(t, "CheckHealth", &b.checks, 0)
	})
}

func TestUseHealthACompletedTaskKeepsTheHostReadyAndAFailedOneDoesNot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, registry := healthHost(t, host.WithPanicPolicy(host.PanicIsolate))
		h.Add(newCheckingMember("b"),
			host.NewTask("task", func(context.Context) error { return nil }),
			host.NewGroup("tasks", host.NewTask("inner", func(context.Context) error { return nil })))
		r := runHost(t, h)
		synctest.Wait()
		checkHealth(t, "completed", registry, healthOK())
		r.cancel()
		r.check(t, nil)
	})
	synctest.Test(t, func(t *testing.T) {
		h, registry := healthHost(t, host.WithPanicPolicy(host.PanicIsolate))
		h.Add(newCheckingMember("b"), host.NewTask("task", func(context.Context) error { panic("boom") }))
		r := runHost(t, h)
		synctest.Wait()
		want := healthOK()
		want.status = health.StateUnready
		want.checks["supervisor.ready"] = `runner "task" exited with a panic and is isolated`
		checkHealth(t, "panicked", registry, want)
		r.cancel()
		if err := r.wait(t); err == nil {
			t.Error("Run = nil, want the isolated panic")
		}
	})
}

// checkingTask is a checkingMember that is a Task.
type checkingTask struct{ *checkingMember }

func (checkingTask) Completes() bool { return true }

func TestUseHealthTheCheckOfACompletedTaskPassesUntilTheHostStops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, registry := healthHost(t)
		b := checkingTask{newCheckingMember("b")}
		h.Add(newHosted("a"), b)
		r := runHost(t, h)
		synctest.Wait()
		// The Host is not ready while a Task runs.
		running := healthOK()
		running.status, running.checks["supervisor.ready"] = health.StateUnready, "supervisor is starting"
		checkHealth(t, "running", registry, running)
		checkCount(t, "CheckHealth", &b.checks, 1)
		b.exit(nil)
		synctest.Wait()
		checkHealth(t, "completed", registry, healthOK())
		r.cancel()
		r.check(t, nil)
		checkHealth(t, "returned", registry, healthStopped())
		checkCount(t, "CheckHealth", &b.checks, 1)
	})
}

func TestUseHealthATaskThatFailedIsNotReadyBeforeTheHostDealsWithIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, registry := healthHost(t)
		b, dealt := checkingTask{newCheckingMember("b")}, make(chan struct{})
		// The first call of Err is the Host's, which is held.
		var held atomic.Bool
		b.onErr = func() {
			if held.CompareAndSwap(false, true) {
				<-dealt
			}
		}
		h.Add(b)
		r := runHost(t, h)
		synctest.Wait()
		cause := errors.New("cannot migrate")
		b.exit(cause)
		synctest.Wait()
		checkHealth(t, "failed", registry, healthNotReady("supervisor is starting", "exited"))
		close(dealt)
		r.check(t, cause)
		checkCount(t, "CheckHealth", &b.checks, 0)
	})
}

func TestUseHealthReportsAFailingHealthChecker(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, registry := healthHost(t)
		b := newCheckingMember("b")
		b.healthErr = errors.New("queue unreachable")
		h.Add(b)
		r := runHost(t, h)
		synctest.Wait()
		want := healthOK()
		want.status, want.checks["b"] = health.StateUnready, "queue unreachable"
		checkHealth(t, "running", registry, want)
		r.cancel()
		r.check(t, nil)
	})
}

func TestUseHealthStripsURLCredentialsFromAHealthCheckerError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, registry := healthHost(t)
		b := newCheckingMember("b")
		b.healthErr = &url.Error{Op: "Get", URL: "https://api.example/ping?access_token=s3cret", Err: errors.New("connection refused")}
		h.Add(b)
		r := runHost(t, h)
		synctest.Wait()
		want := healthOK()
		want.status, want.checks["b"] = health.StateUnready, `Get "https://api.example/ping[redacted]": connection refused`
		checkHealth(t, "running", registry, want)
		for _, c := range registry.Snapshot(t.Context()).Checks {
			if strings.Contains(c.Error, "s3cret") {
				t.Errorf("check %q = %q, which holds the token", c.Name, c.Error)
			}
		}
		r.cancel()
		r.check(t, nil)
	})
}

// The panic value is served by /status, so a credential in a URL it holds must not be in it.
func TestUseHealthStripsURLCredentialsFromAHealthCheckerPanic(t *testing.T) {
	urlErr := &url.Error{Op: "Get", URL: "https://api.example/ping?access_token=s3cret", Err: errors.New("connection refused")}
	tests := []struct {
		name  string
		value any
		want  string
	}{
		{"error", urlErr, `host: "b" panicked: Get "https://api.example/ping[redacted]": connection refused`},
		{"string", urlErr.Error(), "*host.PanicError [redacted]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h, registry := healthHost(t)
				b := newCheckingMember("b")
				b.panicWith = tt.value
				h.Add(b)
				r := runHost(t, h)
				synctest.Wait()
				want := healthOK()
				want.status, want.checks["b"] = health.StateUnready, tt.want
				checkHealth(t, "running", registry, want)
				for _, c := range registry.Snapshot(t.Context()).Checks {
					if strings.Contains(c.Error, "s3cret") {
						t.Errorf("check %q = %q, which holds the token", c.Name, c.Error)
					}
				}
				r.cancel()
				r.check(t, nil)
			})
		})
	}
}

func TestUseHealthIsDownOnceAStartFails(t *testing.T) {
	h, registry := healthHost(t)
	boom := errors.New("bind failed")
	failing := newHosted("failing")
	failing.onStart = func(context.Context) error { return boom }
	h.Add(newCheckingMember("b"), failing)
	runHost(t, h).check(t, boom)
	checkHealth(t, "returned", registry, healthStopped())
}

func TestUseHealthIsDownWhenItsCompanionNeverStarts(t *testing.T) {
	opts := paths.Options{RuntimeDir: t.TempDir()}
	holder, err := AcquireInstance(lockIdentity(), opts)
	if err != nil {
		t.Fatalf("AcquireInstance: %v", err)
	}
	defer holder.Release()
	h, registry := healthHost(t)
	UseInstanceLock(h, lockIdentity(), opts)
	runHost(t, h).check(t, ErrAlreadyRunning)
	want := healthStopped()
	delete(want.checks, "b")
	checkHealth(t, "returned", registry, want)
}

func TestUseHealthIsDownThoughItsStopIsNotWaitedFor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, registry := healthHost(t, host.WithGrace(time.Second))
		b, held := newCheckingMember("b"), make(chan struct{})
		b.onStop = func(context.Context) error { <-held; return nil }
		h.Add(b)
		r := runHost(t, h)
		synctest.Wait()
		r.cancel()
		r.check(t, host.ErrStopTimeout)
		checkHealth(t, "returned", registry, healthStopped())
		close(held)
	})
}

func TestUseHealthChecksTheMembersOfALaterBatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, registry := healthHost(t)
		b, starting, started := newCheckingMember("b"), make(chan struct{}), make(chan struct{})
		slow := newHosted("slow")
		slow.onStart = func(context.Context) error { close(starting); <-started; return nil }
		h.Add(host.NewTask("handler", func(context.Context) error { h.Add(slow, host.NewGroup("group", b)); return nil }))
		r := runHost(t, h)
		<-starting
		checkHealth(t, "starting", registry, healthNotReady(`supervisor is starting runner "slow"`, "not started"))
		close(started)
		synctest.Wait()
		checkHealth(t, "running", registry, healthOK())
		r.cancel()
		r.check(t, nil)
	})
}

func TestUseHealthARejectedCheckIsAFailureOfTheCompanion(t *testing.T) {
	tests := []struct {
		name string
		held string // a check the Health already has
		add  func(h *host.Host)
	}{
		{"a member named like a check", "b", func(h *host.Host) { h.Add(newCheckingMember("b")) }},
		{"a member named like a check of UseHealth", "", func(h *host.Host) { h.Add(newCheckingMember("supervisor.ready")) }},
		{"a check named like one of UseHealth", "supervisor.live", func(*host.Host) {}},
		{"two members of a name", "", func(h *host.Host) {
			h.Add(newCheckingMember("b"), host.NewGroup("group", newCheckingMember("b")))
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, registry, a := newTestHost(t), health.New(), newHosted("a")
			if tt.held != "" {
				if err := registry.Add(tt.held, func(context.Context) error { return nil }); err != nil {
					t.Fatal(err)
				}
			}
			UseHealth(h, registry)
			h.Add(a)
			tt.add(h)
			runHost(t, h).check(t, health.ErrDuplicateCheck)
			a.checkCalls(t)
		})
	}

	t.Run("a member of a later batch", func(t *testing.T) {
		h, _ := healthHost(t)
		h.Add(newHosted("a"), host.NewTask("handler", func(context.Context) error {
			h.Add(newCheckingMember("supervisor.live"))
			return nil
		}))
		err := runHost(t, h).wait(t)
		if !errors.Is(err, health.ErrDuplicateCheck) || !strings.Contains(err.Error(), `"health"`) {
			t.Errorf("Run = %v, want %v of the companion", err, health.ErrDuplicateCheck)
		}
	})

	t.Run("nil health", func(t *testing.T) {
		h, a := newTestHost(t), newHosted("a")
		UseHealth(h, nil)
		h.Add(a)
		if err := runHost(t, h).wait(t); err == nil || !strings.Contains(err.Error(), "daemon: nil health") {
			t.Errorf("Run = %v, want the nil health", err)
		}
		a.checkCalls(t)
	})
}

func TestUseHealthCallsNoCheckHealthUntilEveryMemberOfTheNameHasStarted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, registry := healthHost(t)
		b, started := newCheckingMember("b"), make(chan struct{})
		b.onStart = func(context.Context) error { <-started; return nil }
		h.Add(host.NewGroup("first", newHosted("b")), host.NewGroup("second", b))
		r := runHost(t, h)
		synctest.Wait()
		checkHealth(t, "starting", registry, healthNotReady(`supervisor is starting runner "b"`, "starting"))
		checkCount(t, "CheckHealth", &b.checks, 0)
		close(started)
		synctest.Wait()
		checkHealth(t, "running", registry, healthOK())
		r.cancel()
		r.check(t, nil)
	})
}

func TestUseHealthStaysLiveWhileAMemberCalledHealthHasStopped(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, registry := healthHost(t)
		b := newCheckingMember("b")
		stopping, release := b.holdStop()
		h.Add(b, host.NewGroup("group", newHosted("health")))
		r := runHost(t, h)
		synctest.Wait()
		r.cancel()
		<-stopping
		checkHealth(t, "stopping", registry, healthNotReady("supervisor is stopping", "supervisor is stopping"))
		close(release)
		r.check(t, nil)
		checkHealth(t, "returned", registry, healthStopped())
	})
}

func TestUseSystemdWatchdogPingsOnlyWhileUseHealthIsLive(t *testing.T) {
	path, conn := sdNotifySocket(t)
	clock, registry, ready := newManualClock(), health.New(), make(readiness)
	var alive atomic.Bool
	err := registry.Add("heart", func(context.Context) error {
		if !alive.Load() {
			return errors.New("no pulse")
		}
		return nil
	}, health.Liveness)
	if err != nil {
		t.Fatal(err)
	}
	h := systemdHost(t, sdEnv{"NOTIFY_SOCKET": path, "WATCHDOG_USEC": "2000000"}, host.WithClock(clock))
	UseHealth(h, registry)
	// An unready member holds no ping back.
	b := newCheckingMember("b")
	b.healthErr = errors.New("queue unreachable")
	h.Add(b, observingMember{newHosted("ready"), ready})
	r := runHost(t, h)
	sdReceive(t, conn, systemd.Ready)
	<-ready
	for _, d := range []time.Duration{0, time.Second, time.Second} {
		clock.Advance(d)
		sdSilent(t, conn)
	}
	alive.Store(true)
	clock.Advance(time.Second)
	sdReceive(t, conn, systemd.Watchdog)
	r.cancel()
	r.check(t, nil)
	sdReceive(t, conn, systemd.Stopping)
}

// wantHealth is the expected state of a snapshot: its overall status, and the error text each
// named check fails with, or "" for a check that passes.
type wantHealth struct {
	status health.State
	checks map[string]string
}

// checkHealth takes a snapshot of h and compares it with want. Every check of the snapshot must be
// named in want.checks, and a failing check's error must contain the text want gives for it.
func checkHealth(t *testing.T, phase string, h *health.Health, want wantHealth) {
	t.Helper()
	snap := h.Snapshot(context.Background())
	if snap.Status != want.status {
		t.Errorf("%s: status = %q, want %q (checks %+v)", phase, snap.Status, want.status, snap.Checks)
	}
	if snap.Live != (want.status != health.StateDown) {
		t.Errorf("%s: live = %v with status %q", phase, snap.Live, want.status)
	}
	if snap.Ready != (want.status == health.StateOK) {
		t.Errorf("%s: ready = %v with status %q", phase, snap.Ready, want.status)
	}
	if len(snap.Checks) != len(want.checks) {
		t.Errorf("%s: %d checks, want %d: %+v", phase, len(snap.Checks), len(want.checks), snap.Checks)
	}
	for _, c := range snap.Checks {
		msg, ok := want.checks[c.Name]
		switch {
		case !ok:
			t.Errorf("%s: unexpected check %q", phase, c.Name)
		case msg == "" && c.Status != health.CheckPass:
			t.Errorf("%s: check %q = %s %q, want pass", phase, c.Name, c.Status, c.Error)
		case msg != "" && (c.Status != health.CheckFail || !strings.Contains(c.Error, msg)):
			t.Errorf("%s: check %q = %s %q, want fail with %q", phase, c.Name, c.Status, c.Error, msg)
		}
	}
}
