package daemon

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.vipengele.org/cli/spec/paths"
	"go.vipengele.org/commons/execctx"
	"go.vipengele.org/daemon/systemd"
	"go.vipengele.org/httpserver/health"
)

// sdEnv is a lookup backed by a map, the environment a test hands to WithSystemd.
type sdEnv map[string]string

func (e sdEnv) lookup(key string) (string, bool) {
	v, ok := e[key]
	return v, ok
}

// sdSocket listens on a unixgram socket, as systemd does on NOTIFY_SOCKET, in a short directory
// removed when the test ends, so that the path fits a socket address. It returns the socket's
// path and the listening end.
func sdSocket(t *testing.T) (string, *net.UnixConn) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("no unixgram sockets on windows")
	}
	dir, err := os.MkdirTemp("", "sd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "notify")
	conn, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		t.Fatalf("listen %q: %v", path, err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return path, conn
}

// sdNotifySocket is sdSocket for a test that needs a notification to be sent: it skips the test
// off linux, where systemd.Notify sends nothing. A test that checks only for silence uses sdSocket
// and runs everywhere unixgram sockets exist.
func sdNotifySocket(t *testing.T) (string, *net.UnixConn) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("systemd notifies only on linux")
	}
	return sdSocket(t)
}

// sdReceive fails the test unless the next datagram on conn, within a few seconds, is want.
func sdReceive(t *testing.T, conn *net.UnixConn, want string) {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 256)
	n, err := conn.Read(buf)
	if err != nil {
		t.Fatalf("read datagram: %v, want %q", err, want)
	}
	if got := string(buf[:n]); got != want {
		t.Errorf("datagram = %q, want %q", got, want)
	}
}

// sdSilent fails the test when a datagram is waiting on conn. Every send it guards against is
// made before the call that would cause it returns, so a short wait is enough.
func sdSilent(t *testing.T, conn *net.UnixConn) {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(50 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 256)
	n, err := conn.Read(buf)
	if err == nil {
		t.Errorf("datagram %q sent, want none", buf[:n])
		return
	}
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("read datagram: %v", err)
	}
}

// systemdRecords returns the records in log about the systemd notification protocol.
func systemdRecords(log *capturedLog) []logged {
	var out []logged
	for _, r := range log.all() {
		if strings.HasPrefix(r.msg, "systemd ") {
			out = append(out, r)
		}
	}
	return out
}

// checkSystemdWarning fails the test unless records is one Warn record msg carrying an error.
func checkSystemdWarning(t *testing.T, records []logged, msg string) {
	t.Helper()
	if len(records) != 1 {
		t.Fatalf("systemd records = %v, want one %q", records, msg)
	}
	r := records[0]
	if r.level != slog.LevelWarn || r.msg != msg {
		t.Errorf("record = %v %q, want %v %q", r.level, r.msg, slog.LevelWarn, msg)
	}
	if v, ok := r.attrs["err"]; !ok {
		t.Errorf("record %q: no err attribute", r.msg)
	} else if errAttr(v) == nil {
		t.Errorf("record %q: err = %v, want an error", r.msg, v)
	}
}

func TestNewRejectsANilSystemdLookup(t *testing.T) {
	s, err := New([]Runner{&fakeRunner{name: "a"}}, WithSystemd(nil))
	if err == nil {
		t.Fatal("New with a nil systemd lookup succeeded")
	}
	if s != nil {
		t.Error("New returned a Supervisor alongside an error")
	}
}

func TestSystemdReadyIsSentAfterEveryStartHasReturned(t *testing.T) {
	path, conn := sdNotifySocket(t)
	a, b := newScripted("a"), newScripted("b")
	b.hangStart = true
	h := launchRun(t, []Option{WithSystemd(sdEnv{"NOTIFY_SOCKET": path}.lookup)}, a, b)

	<-a.started
	<-b.started
	sdSilent(t, conn)

	b.free()
	<-h.waiting
	sdReceive(t, conn, systemd.Ready)
	sdSilent(t, conn)

	h.cancelRun()
	if err := <-h.result; err != nil {
		t.Errorf("Run = %v, want nil", err)
	}
	h.finish()
}

func TestSystemdStoppingIsSentAtShutdown(t *testing.T) {
	path, conn := sdNotifySocket(t)
	h := runScriptedWith(t, []Option{WithSystemd(sdEnv{"NOTIFY_SOCKET": path}.lookup)}, newScripted("a"))
	sdReceive(t, conn, systemd.Ready)

	h.cancelRun()
	if err := <-h.result; err != nil {
		t.Errorf("Run = %v, want nil", err)
	}
	sdReceive(t, conn, systemd.Stopping)
	sdSilent(t, conn)
	h.finish()
}

func TestSystemdStoppingWithoutReadyWhenAStartFails(t *testing.T) {
	path, conn := sdNotifySocket(t)
	boom := errors.New("boom")
	a, b := newScripted("a"), newScripted("b")
	b.startErr = boom
	h := launchRun(t, []Option{WithSystemd(sdEnv{"NOTIFY_SOCKET": path}.lookup)}, a, b)

	if err := <-h.result; !errors.Is(err, boom) {
		t.Errorf("Run = %v, want the start error %v", err, boom)
	}
	sdReceive(t, conn, systemd.Stopping)
	sdSilent(t, conn)
	h.finish()
}

func TestSystemdSendsNothingWhenTheInstanceLockIsHeld(t *testing.T) {
	path, conn := sdSocket(t)
	opts := paths.Options{RuntimeDir: t.TempDir()}
	holder, err := AcquireInstance(lockIdentity(), opts)
	if err != nil {
		t.Fatalf("AcquireInstance: %v", err)
	}
	defer holder.Release()

	s, err := New([]Runner{&fakeRunner{name: "a"}},
		WithInstanceLock(lockIdentity(), opts), WithSystemd(sdEnv{"NOTIFY_SOCKET": path}.lookup))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := s.Run(context.Background()); !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("Run = %v, want ErrAlreadyRunning", err)
	}
	sdSilent(t, conn)
}

func TestSystemdCoexistsWithReady(t *testing.T) {
	path, conn := sdNotifySocket(t)
	var n atomic.Int32
	h := runScriptedWith(t, []Option{countReady(&n), WithSystemd(sdEnv{"NOTIFY_SOCKET": path}.lookup)},
		newScripted("a"))
	checkReadyCalls(t, &n, 1)
	sdReceive(t, conn, systemd.Ready)

	h.cancelRun()
	if err := <-h.result; err != nil {
		t.Errorf("Run = %v, want nil", err)
	}
	checkReadyCalls(t, &n, 1)
	sdReceive(t, conn, systemd.Stopping)
	h.finish()
}

func TestSystemdWatchdogPingsEveryHalfInterval(t *testing.T) {
	path, conn := sdNotifySocket(t)
	clock := newManualClock()
	env := sdEnv{"NOTIFY_SOCKET": path, "WATCHDOG_USEC": "2000000"}
	h := runScriptedWith(t, []Option{WithClock(clock), WithSystemd(env.lookup)}, newScripted("a"))
	sdReceive(t, conn, systemd.Ready)
	if got := clock.pending(); got != 1 {
		t.Fatalf("%d timers pending, want the watchdog's", got)
	}

	clock.Advance(0)
	sdReceive(t, conn, systemd.Watchdog)
	clock.Advance(time.Second - time.Millisecond)
	sdSilent(t, conn)
	clock.Advance(time.Millisecond)
	sdReceive(t, conn, systemd.Watchdog)
	clock.Advance(time.Second)
	sdReceive(t, conn, systemd.Watchdog)
	sdSilent(t, conn)

	h.cancelRun()
	if err := <-h.result; err != nil {
		t.Errorf("Run = %v, want nil", err)
	}
	h.finish()
}

func TestSystemdWatchdogStopsPingingAtStopping(t *testing.T) {
	path, conn := sdNotifySocket(t)
	clock := newManualClock()
	env := sdEnv{"NOTIFY_SOCKET": path, "WATCHDOG_USEC": "2000000"}
	h := runScriptedWith(t, []Option{WithClock(clock), WithSystemd(env.lookup)}, newScripted("a"))
	sdReceive(t, conn, systemd.Ready)

	h.cancelRun()
	if err := <-h.result; err != nil {
		t.Errorf("Run = %v, want nil", err)
	}
	sdReceive(t, conn, systemd.Stopping)
	awaitNoTimers(t, clock)
	clock.Advance(time.Hour)
	sdSilent(t, conn)
	h.finish()
}

func TestSystemdWatchdogDoesNotPingWhileLivenessFails(t *testing.T) {
	path, conn := sdNotifySocket(t)
	clock := newManualClock()
	var alive atomic.Bool
	registry := health.New()
	err := registry.Add("heart", func(context.Context) error {
		if !alive.Load() {
			return errors.New("no pulse")
		}
		return nil
	}, health.Liveness)
	if err != nil {
		t.Fatal(err)
	}
	env := sdEnv{"NOTIFY_SOCKET": path, "WATCHDOG_USEC": "2000000"}
	h := runScriptedWith(t, []Option{WithClock(clock), WithHealth(registry), WithSystemd(env.lookup)},
		newScripted("a"))
	sdReceive(t, conn, systemd.Ready)

	for _, d := range []time.Duration{0, time.Second, time.Second} {
		clock.Advance(d)
		sdSilent(t, conn)
	}
	alive.Store(true)
	clock.Advance(time.Second)
	sdReceive(t, conn, systemd.Watchdog)

	h.cancelRun()
	if err := <-h.result; err != nil {
		t.Errorf("Run = %v, want nil", err)
	}
	sdReceive(t, conn, systemd.Stopping)
	h.finish()
}

func TestSystemdWatchdogChecksAndPingFailureCarryTheExecutionNode(t *testing.T) {
	path, conn := sdNotifySocket(t)
	clock := newManualClock()
	capture, logger := newCapture()
	checkID := make(chan string, 1)
	registry := health.New()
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
	h := runScriptedWith(t, []Option{WithClock(clock), WithLogger(logger), WithHealth(registry), WithSystemd(env.lookup)},
		newScripted("a"))
	t.Cleanup(h.finish)
	sdReceive(t, conn, systemd.Ready)
	id := execctx.ID(h.startCtx[0])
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

	h.cancelRun()
	if err := <-h.result; err != nil {
		t.Errorf("Run = %v, want nil", err)
	}
}

func TestSystemdWatchdogTickRunningAtDisarmNeitherPingsNorRearms(t *testing.T) {
	clock := newManualClock()
	var w watchdog
	checking, release := make(chan struct{}), make(chan struct{})
	var pings atomic.Int32
	w.arm(clock, time.Second, func() bool {
		close(checking)
		<-release
		return true
	}, func() { pings.Add(1) })

	ticked := make(chan struct{})
	go func() {
		defer close(ticked)
		clock.Advance(0)
	}()
	<-checking
	w.disarm()
	close(release)
	<-ticked

	if got := pings.Load(); got != 0 {
		t.Errorf("pinged %d times after disarm, want none", got)
	}
	if got := clock.pending(); got != 0 {
		t.Errorf("%d timers pending after disarm, want none", got)
	}
}

// watchdogDue returns how long from now each tick armed on clock falls due.
func watchdogDue(clock *manualClock) []time.Duration {
	clock.mu.Lock()
	defer clock.mu.Unlock()
	var due []time.Duration
	for _, timer := range clock.timers {
		due = append(due, timer.when.Sub(clock.now))
	}
	return due
}

func TestSystemdWatchdogFirstCheckRunsAtArming(t *testing.T) {
	clock := newManualClock()
	start := clock.Now()
	var w watchdog
	var checks, pings []time.Duration
	// A first check longer than half the period: its ping still falls well inside the interval,
	// two periods, that systemd allows from READY=1.
	w.arm(clock, time.Second, func() bool {
		checks = append(checks, clock.Now().Sub(start))
		clock.Advance(600 * time.Millisecond)
		return true
	}, func() { pings = append(pings, clock.Now().Sub(start)) })
	t.Cleanup(w.disarm)

	if want := []time.Duration{0}; !slices.Equal(watchdogDue(clock), want) {
		t.Fatalf("first tick armed due in %v, want %v", watchdogDue(clock), want)
	}
	clock.Advance(0)
	if want := []time.Duration{0}; !slices.Equal(checks, want) {
		t.Errorf("checks started at %v, want %v", checks, want)
	}
	if want := []time.Duration{600 * time.Millisecond}; !slices.Equal(pings, want) {
		t.Errorf("pinged at %v, want %v", pings, want)
	}
	if want := []time.Duration{400 * time.Millisecond}; !slices.Equal(watchdogDue(clock), want) {
		t.Errorf("second tick armed due in %v, want %v", watchdogDue(clock), want)
	}
}

func TestSystemdWatchdogTicksOnePeriodApartWhateverTheCheckTakes(t *testing.T) {
	clock := newManualClock()
	start := clock.Now()
	var w watchdog
	var checks []time.Duration
	var pings atomic.Int32
	w.arm(clock, time.Second, func() bool {
		checks = append(checks, clock.Now().Sub(start))
		clock.Advance(600 * time.Millisecond)
		return true
	}, func() {
		pings.Add(1)
		clock.Advance(100 * time.Millisecond)
	})
	t.Cleanup(w.disarm)

	clock.Advance(0)
	if got := pings.Load(); got != 1 {
		t.Fatalf("%d pings after the first tick, want 1", got)
	}
	// The first check and its ping took 700ms of the period, so the second tick is 300ms away.
	clock.Advance(299 * time.Millisecond)
	if got := pings.Load(); got != 1 {
		t.Fatalf("%d pings before the period ends, want 1", got)
	}
	clock.Advance(time.Millisecond)
	if got := pings.Load(); got != 2 {
		t.Errorf("%d pings one period after the first tick started, want 2", got)
	}
	if want := []time.Duration{0, time.Second}; !slices.Equal(checks, want) {
		t.Errorf("checks started at %v, want %v", checks, want)
	}
}

func TestSystemdWatchdogCheckOutlivingThePeriodArmsTheNextTickAtOnce(t *testing.T) {
	clock := newManualClock()
	var w watchdog
	var pings atomic.Int32
	w.arm(clock, time.Second, func() bool {
		clock.Advance(1500 * time.Millisecond)
		return true
	}, func() {
		pings.Add(1)
		clock.Advance(100 * time.Millisecond)
	})
	t.Cleanup(w.disarm)

	clock.Advance(0)
	if got := pings.Load(); got != 1 {
		t.Fatalf("%d pings after the first tick, want 1", got)
	}
	if want := []time.Duration{0}; !slices.Equal(watchdogDue(clock), want) {
		t.Errorf("ticks armed due in %v, want %v", watchdogDue(clock), want)
	}
}

// firedClock is a clock.Clock whose timers never fire on their own: AfterFunc records f, and its stop
// reports false, as for a timer that has already fired and whose f is about to run.
type firedClock struct {
	now   time.Time
	ticks []func()
}

func (c *firedClock) Now() time.Time { return c.now }

// Sleep returns once ctx ends, since the clock never moves; a d of zero or less returns at once.
func (c *firedClock) Sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	<-ctx.Done()
	return ctx.Err()
}

func (c *firedClock) AfterFunc(_ time.Duration, f func()) func() bool {
	c.ticks = append(c.ticks, f)
	return func() bool { return false }
}

func TestSystemdWatchdogTickFiredBeforeDisarmNeitherChecksNorPingsNorRearms(t *testing.T) {
	clock := &firedClock{}
	var w watchdog
	w.arm(clock, time.Second, func() bool {
		t.Error("liveness checked after disarm")
		return true
	}, func() { t.Error("pinged after disarm") })
	if len(clock.ticks) != 1 {
		t.Fatalf("%d ticks armed, want 1", len(clock.ticks))
	}

	w.disarm()
	clock.ticks[0]()

	if len(clock.ticks) != 1 {
		t.Errorf("%d ticks armed, want no tick armed after disarm", len(clock.ticks)-1)
	}
}

func TestSystemdWatchdogDisarmBeforeArmIsANoOp(t *testing.T) {
	clock := newManualClock()
	var w watchdog
	w.disarm()
	w.arm(clock, time.Second, func() bool { return true }, func() { t.Error("pinged after disarm") })
	if got := clock.pending(); got != 0 {
		t.Errorf("%d timers pending, want none", got)
	}
}

func TestSystemdSendsNothingOutsideSystemd(t *testing.T) {
	_, conn := sdSocket(t)
	clock := newManualClock()
	capture, logger := newCapture()
	env := sdEnv{"WATCHDOG_USEC": "2000000"}
	h := runScriptedWith(t, []Option{WithClock(clock), WithLogger(logger), WithSystemd(env.lookup)},
		newScripted("a"))

	clock.Advance(time.Hour)
	h.cancelRun()
	if err := <-h.result; err != nil {
		t.Errorf("Run = %v, want nil", err)
	}
	sdSilent(t, conn)
	if got := systemdRecords(capture); len(got) != 0 {
		t.Errorf("systemd records = %v, want none", got)
	}
	h.finish()
}

func TestSystemdMalformedWatchdogIsLoggedAndSendsNoPing(t *testing.T) {
	path, conn := sdNotifySocket(t)
	clock := newManualClock()
	capture, logger := newCapture()
	env := sdEnv{"NOTIFY_SOCKET": path, "WATCHDOG_USEC": "soon"}
	h := runScriptedWith(t, []Option{WithClock(clock), WithLogger(logger), WithSystemd(env.lookup)},
		newScripted("a"))
	sdReceive(t, conn, systemd.Ready)
	if got := clock.pending(); got != 0 {
		t.Errorf("%d timers pending, want no watchdog", got)
	}
	checkSystemdWarning(t, systemdRecords(capture), msgWatchdogDisabled)

	clock.Advance(time.Hour)
	sdSilent(t, conn)

	h.cancelRun()
	if err := <-h.result; err != nil {
		t.Errorf("Run = %v, want nil", err)
	}
	sdReceive(t, conn, systemd.Stopping)
	h.finish()
}

func TestSystemdNotifyFailureIsLoggedAndDoesNotFailRun(t *testing.T) {
	path, conn := sdNotifySocket(t)
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	capture, logger := newCapture()
	h := runScriptedWith(t, []Option{WithLogger(logger), WithSystemd(sdEnv{"NOTIFY_SOCKET": path}.lookup)},
		newScripted("a"))
	checkSystemdWarning(t, systemdRecords(capture), msgNotifyFailed)

	h.cancelRun()
	if err := <-h.result; err != nil {
		t.Errorf("Run = %v, want nil", err)
	}
	records := systemdRecords(capture)
	if len(records) != 2 {
		t.Fatalf("systemd records = %v, want one per notification", records)
	}
	for i, want := range []string{systemd.Ready, systemd.Stopping} {
		checkSystemdWarning(t, records[i:i+1], msgNotifyFailed)
		if got := records[i].attrs["state"].String(); got != want {
			t.Errorf("record %d state = %q, want %q", i, got, want)
		}
	}
	h.finish()
}
