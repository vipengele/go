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
)

// sdEnv is a lookup backed by a map, the environment a test hands to host.WithLookupEnv.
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
