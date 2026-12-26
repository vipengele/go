package selfupdate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.vipengele.org/commons/clock"
	"go.vipengele.org/commons/clock/clocktest"
	"go.vipengele.org/commons/logging"
	"go.vipengele.org/daemon"
	"go.vipengele.org/host"
)

const (
	testPath    = "/usr/local/bin/tool"
	testTimeout = 10 * time.Minute
	// failAfter bounds every wait of a test on the scheduler, so that a broken scheduler fails the test
	// rather than hanging it.
	failAfter = 10 * time.Second
)

// armingClock is a clocktest.Manual that reports the delay of every timer armed on it, so that a
// test knows the scheduler has armed its next wait before it advances the clock, and keeps every
// timer, so that a test can tell whether it was stopped and run its callback itself.
type armingClock struct {
	*clocktest.Manual
	armed  chan time.Duration
	timers *timerLog
}

// newArmingClock returns an armingClock that reads start until it is advanced.
func newArmingClock(start time.Time) armingClock {
	return armingClock{Manual: clocktest.New(start), armed: make(chan time.Duration, 64), timers: &timerLog{}}
}

// AfterFunc arms the timer on the clocktest.Manual and keeps it before it reports its delay, so a
// test that has received the delay finds the timer with last.
func (c armingClock) AfterFunc(d time.Duration, f func()) func() bool {
	stop := c.Manual.AfterFunc(d, f)
	t := &armedTimer{d: d, f: f}
	c.timers.add(t)
	c.armed <- d
	return func() bool {
		t.stopped.Store(true)
		return stop()
	}
}

// armedTimer is one AfterFunc call on an armingClock: its delay, its callback, and whether its stop
// function has been called.
type armedTimer struct {
	d       time.Duration
	f       func()
	stopped atomic.Bool
}

// timerLog keeps the timers an armingClock armed, in the order it armed them.
type timerLog struct {
	mu     sync.Mutex
	timers []*armedTimer
}

func (l *timerLog) add(t *armedTimer) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.timers = append(l.timers, t)
}

// last returns the latest timer armed with delay d.
func (l *timerLog) last(d time.Duration) *armedTimer {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := len(l.timers) - 1; i >= 0; i-- {
		if l.timers[i].d == d {
			return l.timers[i]
		}
	}
	return nil
}

// cycleCall is one call of the fake cycle: its context, the clock's time when it began, and the
// channel the test sends the call's return value on.
type cycleCall struct {
	ctx context.Context
	at  time.Time
	ret chan error
}

// record is one log record a captureHandler kept.
type record struct {
	ctx   context.Context
	level slog.Level
	msg   string
	attrs map[string]slog.Value
}

// captureHandler keeps every record logged through it.
type captureHandler struct {
	mu      *sync.Mutex
	records *[]record
}

func (h captureHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h captureHandler) Handle(ctx context.Context, r slog.Record) error {
	rec := record{ctx: ctx, level: r.Level, msg: r.Message, attrs: map[string]slog.Value{}}
	r.Attrs(func(a slog.Attr) bool {
		rec.attrs[a.Key] = a.Value
		return true
	})
	h.mu.Lock()
	defer h.mu.Unlock()
	*h.records = append(*h.records, rec)
	return nil
}

func (h captureHandler) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h captureHandler) WithGroup(string) slog.Handler { return h }

// harness drives one scheduler over an armingClock and a fake cycle.
type harness struct {
	t     *testing.T
	clock armingClock
	start time.Time
	calls chan cycleCall
	quit  chan struct{}
	s     *scheduler

	logMu   sync.Mutex
	records []record
}

// newHarness builds a scheduler over a fake cycle and an armingClock. path is what the scheduler's path
// function returns, and pathErr makes it fail instead.
func newHarness(t *testing.T, settings Settings, pathErr error, opts ...ServiceOption) *harness {
	t.Helper()

	h := &harness{
		t:     t,
		start: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		calls: make(chan cycleCall),
		quit:  make(chan struct{}),
	}
	h.clock = newArmingClock(h.start)
	logger := logging.Wrap(captureHandler{mu: &h.logMu, records: &h.records}, logging.HandlerOptions{})

	cycle := func(ctx context.Context) error {
		c := cycleCall{ctx: ctx, at: h.clock.Now(), ret: make(chan error)}
		select {
		case h.calls <- c:
		case <-h.quit:
			return nil
		}
		select {
		case err := <-c.ret:
			return err
		case <-h.quit:
			return nil
		}
	}
	path := func() (string, error) {
		if pathErr != nil {
			return "", pathErr
		}
		return testPath, nil
	}

	opts = append([]ServiceOption{WithServiceClock(h.clock), WithServiceLogger(logger), WithCycleTimeout(testTimeout)}, opts...)
	s, err := newScheduler(cycle, path, settings, opts...)
	if err != nil {
		t.Fatalf("newScheduler() error = %v", err)
	}
	h.s = s

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), failAfter)
		defer cancel()
		if err := s.Stop(ctx); err != nil {
			t.Errorf("cleanup Stop() = %v", err)
		}
	})
	// Registered last, so it runs first: a cycle the test left blocked returns before Stop waits.
	t.Cleanup(func() { close(h.quit) })

	return h
}

// begin starts the scheduler and returns the delay it armed for the first check.
func (h *harness) begin() time.Duration {
	h.t.Helper()
	if err := h.s.Start(h.t.Context()); err != nil {
		h.t.Fatalf("Start() = %v", err)
	}
	return h.armed()
}

// armed returns the delay of the next timer the scheduler arms.
func (h *harness) armed() time.Duration {
	h.t.Helper()
	select {
	case d := <-h.clock.armed:
		return d
	case <-time.After(failAfter):
		h.t.Fatal("the scheduler armed no timer")
		return 0
	}
}

// wantArmed fails unless the next timer the scheduler arms has delay want.
func (h *harness) wantArmed(want time.Duration) {
	h.t.Helper()
	if got := h.armed(); got != want {
		h.t.Fatalf("armed a timer for %v, want %v", got, want)
	}
}

// wantNoArm fails if the scheduler has armed a timer not yet taken by armed.
func (h *harness) wantNoArm() {
	h.t.Helper()
	select {
	case d := <-h.clock.armed:
		h.t.Fatalf("armed a timer for %v, want none", d)
	default:
	}
}

// call returns the next call of the cycle, after the timer of its timeout was armed.
func (h *harness) call() cycleCall {
	h.t.Helper()
	h.wantArmed(testTimeout)
	select {
	case c := <-h.calls:
		return c
	case <-time.After(failAfter):
		h.t.Fatal("the cycle was not called")
		return cycleCall{}
	}
}

// wantNoCall fails if the cycle has been called.
func (h *harness) wantNoCall() {
	h.t.Helper()
	select {
	case c := <-h.calls:
		h.t.Fatalf("cycle called at %v, want no call", c.at)
	default:
	}
}

// check advances the clock by d, expects a cycle to begin exactly then, returns ret from it and
// expects the scheduler to arm next for the check after it.
func (h *harness) check(d time.Duration, ret error, next time.Duration) cycleCall {
	h.t.Helper()
	want := h.clock.Now().Add(d)
	h.clock.Advance(d)
	c := h.call()
	if !c.at.Equal(want) {
		h.t.Fatalf("cycle called at %v, want %v", c.at, want)
	}
	c.ret <- ret
	h.wantArmed(next)
	return c
}

// logged returns the records logged at level with msg.
func (h *harness) logged(level slog.Level, msg string) []record {
	h.logMu.Lock()
	defer h.logMu.Unlock()
	var out []record
	for _, r := range h.records {
		if r.level == level && r.msg == msg {
			out = append(out, r)
		}
	}
	return out
}

// waitDone fails unless the scheduler ends within failAfter.
func waitDone(t *testing.T, s *scheduler) {
	t.Helper()
	select {
	case <-s.Done():
	case <-time.After(failAfter):
		t.Fatal("the scheduler did not end")
	}
}

// stopAsync calls Stop in a goroutine and returns the channel its result arrives on.
func stopAsync(s *scheduler) <-chan error {
	stopped := make(chan error, 1)
	go func() { stopped <- s.Stop(context.Background()) }()
	return stopped
}

// timer returns the latest timer the scheduler armed with delay d.
func (h *harness) timer(d time.Duration) *armedTimer {
	h.t.Helper()
	t := h.clock.timers.last(d)
	if t == nil {
		h.t.Fatalf("no timer armed for %v", d)
	}
	return t
}

// wantStopped fails unless the scheduler has called the stop function of t.
func (h *harness) wantStopped(t *armedTimer) {
	h.t.Helper()
	if !t.stopped.Load() {
		h.t.Errorf("the timer armed for %v was not stopped", t.d)
	}
}

// wantCallbackRunsNoCycle runs the callback of t, as a timer that fired before it was stopped
// does, and fails if it calls the cycle rather than returning.
func (h *harness) wantCallbackRunsNoCycle(t *armedTimer) {
	h.t.Helper()
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		t.f()
	}()
	select {
	case <-returned:
	case c := <-h.calls:
		h.t.Fatalf("the callback of the timer armed for %v called the cycle at %v", t.d, c.at)
	case <-time.After(failAfter):
		h.t.Fatal("the callback did not return")
	}
}

func TestServiceFirstCheckIsAtTheJitter(t *testing.T) {
	t.Parallel()

	h := newHarness(t, DefaultSettings(), nil)
	j := jitter(testPath, DefaultInterval)
	if j <= 0 {
		t.Fatalf("jitter(%q) = %v, want a positive jitter for this test", testPath, j)
	}

	if got := h.begin(); got != j {
		t.Fatalf("first check armed for %v, want the jitter %v", got, j)
	}
	h.clock.Advance(j - time.Nanosecond)
	h.wantNoCall()
	h.check(time.Nanosecond, nil, DefaultInterval)
}

func TestServiceStartLogsTheFirstCheckAtDebug(t *testing.T) {
	t.Parallel()

	h := newHarness(t, Settings{Interval: 2 * time.Hour, AutoApply: true}, nil)
	j := h.begin()

	got := h.logged(slog.LevelDebug, msgScheduled)
	if len(got) != 1 {
		t.Fatalf("logged %d %q records, want 1", len(got), msgScheduled)
	}
	if delay := got[0].attrs["delay"].Duration(); delay != j {
		t.Errorf("record names delay %v, want the jitter %v", delay, j)
	}
	if interval := got[0].attrs["interval"].Duration(); interval != 2*time.Hour {
		t.Errorf("record names interval %v, want 2h", interval)
	}
}

func TestServiceChecksEveryInterval(t *testing.T) {
	t.Parallel()

	h := newHarness(t, Settings{Interval: 2 * time.Hour, AutoApply: true}, nil)
	j := h.begin()
	h.check(j, nil, 2*time.Hour)
	for range 3 {
		h.clock.Advance(2*time.Hour - time.Nanosecond)
		h.wantNoCall()
		h.check(time.Nanosecond, nil, 2*time.Hour)
	}
}

func TestServiceJitterUsesTheIntervalAtStart(t *testing.T) {
	t.Parallel()

	h := newHarness(t, Settings{Interval: 5 * time.Hour}, nil)
	h.s.reload(t.Context(), Settings{Interval: 3 * time.Hour})

	if got, want := h.begin(), jitter(testPath, 3*time.Hour); got != want {
		t.Errorf("first check armed for %v, want %v", got, want)
	}
}

func TestServiceUnresolvablePathChecksAtOnceAndWarns(t *testing.T) {
	t.Parallel()

	h := newHarness(t, DefaultSettings(), errors.New("no executable"))
	if got := h.begin(); got != 0 {
		t.Fatalf("first check armed for %v, want 0", got)
	}
	if got := h.logged(slog.LevelWarn, msgPathUnresolved); len(got) != 1 {
		t.Errorf("logged %d %q warnings, want 1", len(got), msgPathUnresolved)
	}
	h.check(0, nil, DefaultInterval)
}

func TestServiceReloadMovesAWaitingCheckToLastCheckPlusTheNewInterval(t *testing.T) {
	t.Parallel()

	h := newHarness(t, DefaultSettings(), nil)
	j := h.begin()
	first := h.check(j, nil, DefaultInterval)

	h.clock.Advance(time.Hour)
	h.s.reload(t.Context(), Settings{Interval: 3 * time.Hour, AutoApply: true})
	h.wantArmed(2 * time.Hour)

	c := h.check(2*time.Hour, nil, 3*time.Hour)
	if want := first.at.Add(3 * time.Hour); !c.at.Equal(want) {
		t.Errorf("second check at %v, want %v", c.at, want)
	}
}

func TestServiceReloadChecksAtOnceWhenTheNewIntervalHasPassed(t *testing.T) {
	t.Parallel()

	h := newHarness(t, DefaultSettings(), nil)
	j := h.begin()
	h.check(j, nil, DefaultInterval)

	h.clock.Advance(5 * time.Hour)
	h.s.reload(t.Context(), Settings{Interval: 2 * time.Hour, AutoApply: true})
	h.wantArmed(0)
	h.check(0, nil, 2*time.Hour)
}

func TestServiceReloadDoesNotMoveTheFirstCheck(t *testing.T) {
	t.Parallel()

	h := newHarness(t, DefaultSettings(), nil)
	j := h.begin()

	h.s.reload(t.Context(), Settings{Interval: 2 * time.Hour, AutoApply: true})
	h.wantNoArm()
	h.check(j, nil, 2*time.Hour)
}

func TestServiceReloadDuringACheckSchedulesTheNextWithTheNewInterval(t *testing.T) {
	t.Parallel()

	h := newHarness(t, DefaultSettings(), nil)
	j := h.begin()
	h.clock.Advance(j)
	c := h.call()

	h.s.reload(t.Context(), Settings{Interval: 2 * time.Hour, AutoApply: true})
	h.wantNoArm()
	c.ret <- nil
	h.wantArmed(2 * time.Hour)
}

func TestServiceReloadOfTheSameIntervalKeepsTheSchedule(t *testing.T) {
	t.Parallel()

	h := newHarness(t, DefaultSettings(), nil)
	j := h.begin()
	h.check(j, nil, DefaultInterval)

	h.s.reload(t.Context(), Settings{AutoApply: true})
	h.wantNoArm()
}

func TestServiceReloadTogglesAutoApply(t *testing.T) {
	t.Parallel()

	h := newHarness(t, DefaultSettings(), nil)
	if !h.s.autoApply() {
		t.Fatal("autoApply() = false, want true from DefaultSettings")
	}
	h.s.reload(t.Context(), Settings{Interval: DefaultInterval, AutoApply: false})
	if h.s.autoApply() {
		t.Error("autoApply() = true after a reload turning it off")
	}
	h.s.reload(t.Context(), Settings{Interval: DefaultInterval, AutoApply: true})
	if !h.s.autoApply() {
		t.Error("autoApply() = false after a reload turning it on")
	}
}

func TestServiceReloadOfAnInvalidIntervalKeepsTheCurrentOneAndWarns(t *testing.T) {
	t.Parallel()

	h := newHarness(t, Settings{Interval: 2 * time.Hour, AutoApply: true}, nil)
	j := h.begin()
	h.check(j, nil, 2*time.Hour)

	h.s.reload(t.Context(), Settings{Interval: time.Minute, AutoApply: false})
	h.wantNoArm()
	if h.s.autoApply() {
		t.Error("autoApply() = true, want the reload's false despite its invalid interval")
	}
	got := h.logged(slog.LevelWarn, msgReloadRejected)
	if len(got) != 1 {
		t.Fatalf("logged %d %q warnings, want 1", len(got), msgReloadRejected)
	}
	if kept := got[0].attrs["interval"].Duration(); kept != 2*time.Hour {
		t.Errorf("warning names interval %v, want the kept 2h", kept)
	}

	h.clock.Advance(2*time.Hour - time.Nanosecond)
	h.wantNoCall()
	h.check(time.Nanosecond, nil, 2*time.Hour)
}

func TestServiceStopWhileWaitingForTheJitter(t *testing.T) {
	t.Parallel()

	h := newHarness(t, DefaultSettings(), nil)
	j := h.begin()
	first := h.timer(j)

	if err := h.s.Stop(context.Background()); err != nil {
		t.Fatalf("Stop() = %v", err)
	}
	waitDone(t, h.s)
	if err := h.s.Err(); err != nil {
		t.Errorf("Err() = %v, want nil after Stop", err)
	}
	h.wantStopped(first)
	h.clock.Advance(j)
	h.wantNoCall()
	h.wantNoArm()
}

func TestServiceStopBetweenChecks(t *testing.T) {
	t.Parallel()

	h := newHarness(t, DefaultSettings(), nil)
	j := h.begin()
	h.check(j, nil, DefaultInterval)
	next := h.timer(DefaultInterval)

	if err := h.s.Stop(context.Background()); err != nil {
		t.Fatalf("Stop() = %v", err)
	}
	waitDone(t, h.s)
	if err := h.s.Err(); err != nil {
		t.Errorf("Err() = %v, want nil after Stop", err)
	}
	h.wantStopped(next)
	h.s.reload(t.Context(), Settings{Interval: time.Hour, AutoApply: true})
	h.clock.Advance(DefaultInterval)
	h.wantNoCall()
	h.wantNoArm()
}

func TestServiceStopDuringACheckCancelsItAndWaitsForIt(t *testing.T) {
	t.Parallel()

	h := newHarness(t, DefaultSettings(), nil)
	j := h.begin()
	h.clock.Advance(j)
	c := h.call()

	stopped := stopAsync(h.s)
	select {
	case <-c.ctx.Done():
	case <-time.After(failAfter):
		t.Fatal("Stop did not cancel the check's context")
	}
	select {
	case err := <-stopped:
		t.Fatalf("Stop() = %v before the check returned, want it to wait", err)
	case <-h.s.Done():
		t.Fatal("Done closed before the check returned")
	default:
	}

	c.ret <- c.ctx.Err()
	if err := <-stopped; err != nil {
		t.Fatalf("Stop() = %v", err)
	}
	waitDone(t, h.s)
	if err := h.s.Err(); err != nil {
		t.Errorf("Err() = %v, want nil after Stop", err)
	}
	if got := h.logged(slog.LevelWarn, msgCycleFailed); len(got) != 0 {
		t.Errorf("logged %d %q warnings for a check Stop cancelled, want 0", len(got), msgCycleFailed)
	}
	h.wantNoArm()
}

func TestServiceStopReturnsTheContextErrorWhenACheckOutlastsIt(t *testing.T) {
	t.Parallel()

	h := newHarness(t, DefaultSettings(), nil)
	j := h.begin()
	h.clock.Advance(j)
	c := h.call()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := h.s.Stop(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("Stop() = %v, want context.Canceled", err)
	}
	c.ret <- nil
	waitDone(t, h.s)
}

func TestServiceCheckThatOverrunsTheTimeoutIsCancelledAndTheServiceKeepsTicking(t *testing.T) {
	t.Parallel()

	h := newHarness(t, DefaultSettings(), nil)
	j := h.begin()
	h.clock.Advance(j)
	c := h.call()

	h.clock.Advance(testTimeout)
	select {
	case <-c.ctx.Done():
	case <-time.After(failAfter):
		t.Fatal("the timeout did not cancel the check's context")
	}
	if cause := context.Cause(c.ctx); !errors.Is(cause, context.DeadlineExceeded) {
		t.Errorf("context.Cause() = %v, want context.DeadlineExceeded", cause)
	}

	c.ret <- c.ctx.Err()
	h.wantArmed(DefaultInterval - testTimeout)
	if got := h.logged(slog.LevelWarn, msgCycleTimedOut); len(got) != 1 {
		t.Errorf("logged %d %q warnings, want 1", len(got), msgCycleTimedOut)
	}
	h.check(DefaultInterval-testTimeout, nil, DefaultInterval)
}

func TestServiceCheckContextOutlivesTheStartContextAndKeepsItsValues(t *testing.T) {
	t.Parallel()

	type key struct{}
	h := newHarness(t, DefaultSettings(), nil)
	startCtx, cancel := context.WithCancel(context.WithValue(t.Context(), key{}, "v"))
	if err := h.s.Start(startCtx); err != nil {
		t.Fatalf("Start() = %v", err)
	}
	cancel()
	j := h.armed()

	h.clock.Advance(j)
	c := h.call()
	if err := c.ctx.Err(); err != nil {
		t.Errorf("check context Err() = %v, want nil after the start context ended", err)
	}
	if got := c.ctx.Value(key{}); got != "v" {
		t.Errorf("check context Value() = %v, want the start context's v", got)
	}
	c.ret <- nil
	h.wantArmed(DefaultInterval)
}

func TestServiceCycleTimeoutRecordIsLoggedUnderTheStartContextsValues(t *testing.T) {
	t.Parallel()

	type key struct{}
	h := newHarness(t, DefaultSettings(), nil)
	if err := h.s.Start(context.WithValue(t.Context(), key{}, "v")); err != nil {
		t.Fatalf("Start() = %v", err)
	}
	h.clock.Advance(h.armed())
	c := h.call()
	h.clock.Advance(testTimeout)
	<-c.ctx.Done()
	c.ret <- c.ctx.Err()
	h.wantArmed(DefaultInterval - testTimeout)

	got := h.logged(slog.LevelWarn, msgCycleTimedOut)
	if len(got) != 1 {
		t.Fatalf("logged %d %q warnings, want 1", len(got), msgCycleTimedOut)
	}
	if v := got[0].ctx.Value(key{}); v != "v" {
		t.Errorf("%q record context Value() = %v, want the start context's v", msgCycleTimedOut, v)
	}
}

func TestServiceRejectedReloadIsLoggedUnderTheReloadContextsValues(t *testing.T) {
	t.Parallel()

	type key struct{}
	h := newHarness(t, Settings{Interval: 2 * time.Hour, AutoApply: true}, nil)
	h.s.reload(context.WithValue(t.Context(), key{}, "v"), Settings{Interval: time.Minute})

	got := h.logged(slog.LevelWarn, msgReloadRejected)
	if len(got) != 1 {
		t.Fatalf("logged %d %q warnings, want 1", len(got), msgReloadRejected)
	}
	if v := got[0].ctx.Value(key{}); v != "v" {
		t.Errorf("%q record context Value() = %v, want the reload context's v", msgReloadRejected, v)
	}
}

func TestServiceCheckRequiringARestartEndsTheService(t *testing.T) {
	t.Parallel()

	h := newHarness(t, DefaultSettings(), nil)
	j := h.begin()
	h.clock.Advance(j)
	c := h.call()
	c.ret <- fmt.Errorf("installed v2: %w", daemon.ErrRestartRequired)

	waitDone(t, h.s)
	if err := h.s.Err(); !errors.Is(err, daemon.ErrRestartRequired) {
		t.Errorf("Err() = %v, want daemon.ErrRestartRequired", err)
	}
	h.s.mu.Lock()
	parent := h.s.ctx
	h.s.mu.Unlock()
	if parent.Err() == nil {
		t.Error("the parent context of the checks is not done once the scheduler has ended")
	}
	if got := h.logged(slog.LevelInfo, msgRestartRequired); len(got) != 1 {
		t.Errorf("logged %d %q records, want 1", len(got), msgRestartRequired)
	}
	h.wantNoArm()
	h.clock.Advance(2 * DefaultInterval)
	h.wantNoCall()

	if err := h.s.Stop(context.Background()); err != nil {
		t.Errorf("Stop() = %v", err)
	}
	if err := h.s.Err(); !errors.Is(err, daemon.ErrRestartRequired) {
		t.Errorf("Err() after Stop = %v, want daemon.ErrRestartRequired", err)
	}
}

func TestServiceCheckRequiringARestartWinsOverAConcurrentStop(t *testing.T) {
	t.Parallel()

	h := newHarness(t, DefaultSettings(), nil)
	j := h.begin()
	h.clock.Advance(j)
	c := h.call()

	stopped := stopAsync(h.s)
	<-c.ctx.Done()
	c.ret <- fmt.Errorf("installed v2: %w", daemon.ErrRestartRequired)

	if err := <-stopped; err != nil {
		t.Fatalf("Stop() = %v", err)
	}
	waitDone(t, h.s)
	if err := h.s.Err(); !errors.Is(err, daemon.ErrRestartRequired) {
		t.Errorf("Err() = %v, want daemon.ErrRestartRequired", err)
	}
	h.wantNoArm()
}

func TestServiceKeepsTickingAfterAFailedCheck(t *testing.T) {
	t.Parallel()

	h := newHarness(t, DefaultSettings(), nil)
	j := h.begin()
	h.check(j, errors.New("release server unreachable"), DefaultInterval)

	got := h.logged(slog.LevelWarn, msgCycleFailed)
	if len(got) != 1 {
		t.Fatalf("logged %d %q warnings, want 1", len(got), msgCycleFailed)
	}
	if err := got[0].attrs["err"].String(); !strings.Contains(err, "release server unreachable") {
		t.Errorf("warning err = %q, want the check's error", err)
	}
	select {
	case <-h.s.Done():
		t.Fatal("Done closed after a failed check")
	default:
	}
	h.check(DefaultInterval, nil, DefaultInterval)
}

func TestServiceCheckThatPanicsEndsTheServiceWithAPanicError(t *testing.T) {
	t.Parallel()

	var (
		logMu   sync.Mutex
		records []record
	)
	logger := logging.Wrap(captureHandler{mu: &logMu, records: &records}, logging.HandlerOptions{})
	cause := errors.New("connection refused")
	clock := newArmingClock(time.Unix(0, 0))
	s, err := newScheduler(
		func(context.Context) error { panic(cause) },
		func() (string, error) { return testPath, nil },
		DefaultSettings(),
		WithServiceClock(clock), WithServiceLogger(logger), WithName("updater"),
	)
	if err != nil {
		t.Fatalf("newScheduler() error = %v", err)
	}
	if err := s.Start(t.Context()); err != nil {
		t.Fatalf("Start() = %v", err)
	}
	clock.Advance(<-clock.armed)

	waitDone(t, s)
	var panicErr *host.PanicError
	if err := s.Err(); !errors.As(err, &panicErr) || panicErr.Member != "updater" || panicErr.Value != cause {
		t.Errorf("Err() = %v, want a *host.PanicError of member updater with value %v", err, cause)
	}

	logMu.Lock()
	defer logMu.Unlock()
	var logged []record
	for _, r := range records {
		if r.level == slog.LevelError {
			logged = append(logged, r)
		}
	}
	if len(logged) != 1 || logged[0].msg != msgCheckPanicked {
		t.Fatalf("logged %v at Error, want one %q record", logged, msgCheckPanicked)
	}
	if got := logged[0].attrs["service"].String(); got != "updater" {
		t.Errorf("%q service attr = %q, want updater", msgCheckPanicked, got)
	}
	wantLogged(t, logged[0], cause)
}

func TestServiceStartTwiceFails(t *testing.T) {
	t.Parallel()

	h := newHarness(t, DefaultSettings(), nil)
	h.begin()
	if err := h.s.Start(t.Context()); !errors.Is(err, errServiceStarted) {
		t.Errorf("second Start() = %v, want errServiceStarted", err)
	}
	h.wantNoArm()
}

func TestServiceStopBeforeStartLeavesItNeverStarted(t *testing.T) {
	t.Parallel()

	h := newHarness(t, DefaultSettings(), nil)
	if err := h.s.Stop(context.Background()); err != nil {
		t.Fatalf("Stop() = %v", err)
	}
	if err := h.s.Start(t.Context()); !errors.Is(err, context.Canceled) {
		t.Errorf("Start() after Stop = %v, want context.Canceled", err)
	}
	h.wantNoArm()
	select {
	case <-h.s.Done():
		t.Error("Done closed for a scheduler never started")
	default:
	}
}

func TestNewServiceDefaults(t *testing.T) {
	t.Parallel()

	s, err := newScheduler(func(context.Context) error { return nil }, func() (string, error) { return "", nil }, Settings{})
	if err != nil {
		t.Fatalf("newScheduler() error = %v", err)
	}
	if s.Name() != "selfupdate" {
		t.Errorf("Name() = %q, want selfupdate", s.Name())
	}
	if s.cycleTimeout != 10*time.Minute {
		t.Errorf("cycle timeout = %v, want 10m", s.cycleTimeout)
	}
	if s.interval != DefaultInterval {
		t.Errorf("interval = %v, want %v for a zero Interval", s.interval, DefaultInterval)
	}
	if !clock.IsSystem(s.clock) {
		t.Errorf("clock = %T, want the system clock", s.clock)
	}

	named, err := newScheduler(func(context.Context) error { return nil }, func() (string, error) { return "", nil },
		Settings{}, WithName("updater"))
	if err != nil {
		t.Fatalf("newScheduler(WithName) error = %v", err)
	}
	if named.Name() != "updater" {
		t.Errorf("Name() = %q, want updater", named.Name())
	}
}

func TestNewServiceRejects(t *testing.T) {
	t.Parallel()

	cycle := func(context.Context) error { return nil }
	path := func() (string, error) { return "", nil }
	tests := []struct {
		name     string
		cycle    func(context.Context) error
		path     func() (string, error)
		settings Settings
		opts     []ServiceOption
	}{
		{name: "nil cycle", path: path},
		{name: "nil path", cycle: cycle},
		{name: "interval below the minimum", cycle: cycle, path: path, settings: Settings{Interval: 59 * time.Minute}},
		{name: "negative interval", cycle: cycle, path: path, settings: Settings{Interval: -time.Hour}},
		{name: "nil logger", cycle: cycle, path: path, opts: []ServiceOption{WithServiceLogger(nil)}},
		{name: "nil clock", cycle: cycle, path: path, opts: []ServiceOption{WithServiceClock(nil)}},
		{name: "blank name", cycle: cycle, path: path, opts: []ServiceOption{WithName(" ")}},
		{name: "zero cycle timeout", cycle: cycle, path: path, opts: []ServiceOption{WithCycleTimeout(0)}},
		{name: "negative cycle timeout", cycle: cycle, path: path, opts: []ServiceOption{WithCycleTimeout(-time.Second)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if s, err := newScheduler(tt.cycle, tt.path, tt.settings, tt.opts...); err == nil {
				t.Errorf("newScheduler() = %v, nil; want an error", s)
			}
		})
	}
}

func TestServiceStopWhileStartResolvesThePathArmsNothing(t *testing.T) {
	t.Parallel()

	clock := newArmingClock(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	var s *scheduler
	stopErr := make(chan error, 1)
	path := func() (string, error) {
		stopErr <- s.Stop(context.Background())
		return testPath, nil
	}
	s, err := newScheduler(func(context.Context) error {
		t.Error("cycle called on a scheduler stopped before it armed")
		return nil
	}, path, DefaultSettings(), WithServiceClock(clock))
	if err != nil {
		t.Fatalf("newScheduler() error = %v", err)
	}

	if err := s.Start(t.Context()); !errors.Is(err, context.Canceled) {
		t.Errorf("Start() = %v, want context.Canceled", err)
	}
	if err := <-stopErr; err != nil {
		t.Errorf("Stop() = %v, want nil", err)
	}
	waitDone(t, s)
	select {
	case d := <-clock.armed:
		t.Errorf("armed a timer for %v, want none", d)
	default:
	}
}

func TestServiceReloadStopsTheTimerItReplacesAndItsFiredCallbackRunsNoCycle(t *testing.T) {
	t.Parallel()

	h := newHarness(t, DefaultSettings(), nil)
	j := h.begin()
	h.check(j, nil, DefaultInterval)
	replaced := h.timer(DefaultInterval)

	h.clock.Advance(time.Hour)
	h.s.reload(t.Context(), Settings{Interval: 3 * time.Hour, AutoApply: true})
	h.wantArmed(2 * time.Hour)
	h.wantStopped(replaced)

	h.wantCallbackRunsNoCycle(replaced)
	h.wantNoArm()
	h.check(2*time.Hour, nil, 3*time.Hour)
}

func TestServiceCheckContextEndsOnceTheCheckReturns(t *testing.T) {
	t.Parallel()

	h := newHarness(t, DefaultSettings(), nil)
	j := h.begin()
	c := h.check(j, nil, DefaultInterval)

	if err := c.ctx.Err(); !errors.Is(err, context.Canceled) {
		t.Errorf("check context Err() = %v after the check returned, want context.Canceled", err)
	}
}

// syncClock is a clock.Clock whose time moves only through advance, which runs every callback
// falling due synchronously on the goroutine that calls it, in deadline order. A callback that
// blocks therefore blocks advance.
type syncClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*syncTimer
}

// syncTimer is one AfterFunc call on a syncClock.
type syncTimer struct {
	at time.Time
	f  func()
}

func (c *syncClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// Sleep waits on a timer armed on the clock, so it returns once advance reaches d or ctx ends.
func (c *syncClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if d <= 0 {
		return nil
	}
	fired := make(chan struct{})
	stop := c.AfterFunc(d, func() { close(fired) })
	defer stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-fired:
		return nil
	}
}

func (c *syncClock) AfterFunc(d time.Duration, f func()) func() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &syncTimer{at: c.now.Add(max(d, 0)), f: f}
	c.timers = append(c.timers, t)
	return func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		for i, x := range c.timers {
			if x == t {
				c.timers = append(c.timers[:i], c.timers[i+1:]...)
				return true
			}
		}
		return false
	}
}

// advance moves the clock forward by d and runs each callback due by then, without holding mu.
func (c *syncClock) advance(d time.Duration) {
	c.mu.Lock()
	end := c.now.Add(d)
	c.mu.Unlock()
	for {
		c.mu.Lock()
		first := -1
		for i, t := range c.timers {
			if !t.at.After(end) && (first < 0 || t.at.Before(c.timers[first].at)) {
				first = i
			}
		}
		if first < 0 {
			c.now = end
			c.mu.Unlock()
			return
		}
		t := c.timers[first]
		c.timers = append(c.timers[:first], c.timers[first+1:]...)
		c.now = t.at
		c.mu.Unlock()
		t.f()
	}
}

func TestServiceUnderASynchronousClockFiringReturnsWhileTheCheckRunsAndStopWaitsForIt(t *testing.T) {
	t.Parallel()

	clock := &syncClock{now: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	started := make(chan context.Context, 1)
	release := make(chan struct{})
	cycle := func(ctx context.Context) error {
		started <- ctx
		<-ctx.Done()
		<-release
		return ctx.Err()
	}
	// A path that fails makes the first check due at once, at no delay.
	path := func() (string, error) { return "", errors.New("no path") }
	s, err := newScheduler(cycle, path, DefaultSettings(),
		WithServiceClock(clock), WithServiceLogger(logging.Discard()), WithCycleTimeout(testTimeout))
	if err != nil {
		t.Fatalf("newScheduler() error = %v", err)
	}
	if err := s.Start(t.Context()); err != nil {
		t.Fatalf("Start() = %v", err)
	}

	advanced := make(chan struct{})
	go func() {
		defer close(advanced)
		clock.advance(0)
	}()
	select {
	case <-advanced:
	case <-time.After(failAfter):
		close(release)
		t.Fatal("advance did not return while the check ran")
	}

	var ctx context.Context
	select {
	case ctx = <-started:
	case <-time.After(failAfter):
		t.Fatal("the cycle was not called")
	}

	stopped := stopAsync(s)
	select {
	case <-ctx.Done():
	case <-time.After(failAfter):
		close(release)
		t.Fatal("Stop did not cancel the check's context")
	}
	select {
	case err := <-stopped:
		t.Fatalf("Stop() = %v before the check returned, want it to wait", err)
	case <-s.Done():
		t.Fatal("Done closed before the check returned")
	default:
	}

	close(release)
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatalf("Stop() = %v", err)
		}
	case <-time.After(failAfter):
		t.Fatal("Stop did not return once the check returned")
	}
	waitDone(t, s)
	if err := s.Err(); err != nil {
		t.Errorf("Err() = %v, want nil after Stop", err)
	}
}

func TestServiceLogsTheErrorOfACheck(t *testing.T) {
	t.Parallel()

	cause := errors.New("connection refused")
	tests := []struct {
		name     string
		timedOut bool
		err      error
		level    slog.Level
		msg      string
	}{
		{name: "failed check", err: cause, level: slog.LevelWarn, msg: msgCycleFailed},
		{name: "timed out check", timedOut: true, err: cause, level: slog.LevelWarn, msg: msgCycleTimedOut},
		{name: "restart required", err: errors.Join(daemon.ErrRestartRequired, cause), level: slog.LevelInfo, msg: msgRestartRequired},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t, DefaultSettings(), nil)
			h.clock.Advance(h.begin())
			c := h.call()
			if tt.timedOut {
				h.clock.Advance(testTimeout)
				<-c.ctx.Done()
			}
			c.ret <- tt.err
			if errors.Is(tt.err, daemon.ErrRestartRequired) {
				waitDone(t, h.s)
			} else {
				h.armed()
			}

			got := h.logged(tt.level, tt.msg)
			if len(got) != 1 {
				t.Fatalf("logged %d %q records, want 1", len(got), tt.msg)
			}
			wantLogged(t, got[0], cause)
		})
	}
}
