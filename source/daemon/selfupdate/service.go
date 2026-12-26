package selfupdate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"

	"go.vipengele.org/cli/spec/version"
	"go.vipengele.org/commons/clock"
	"go.vipengele.org/commons/logging"
	"go.vipengele.org/daemon"
	"go.vipengele.org/daemon/internal/urlredact"
	"go.vipengele.org/host"
	"go.vipengele.org/update"
)

// The messages a scheduler logs.
const (
	msgScheduled       = "self-update first check scheduled"
	msgPathUnresolved  = "self-update cannot resolve the binary path; the first check is not delayed"
	msgCycleTimedOut   = "self-update check timed out"
	msgCycleFailed     = "self-update check failed"
	msgCheckPanicked   = "self-update check panicked; no further check runs"
	msgRestartRequired = "self-update installed a new binary; restart required"
	msgReloadRejected  = "self-update interval rejected; keeping the current one"
)

// errServiceStarted is what a second Start returns on a scheduler.
var errServiceStarted = errors.New("selfupdate: service already started")

var _ host.Service = (*scheduler)(nil)

// scheduler is the host.Service that schedules a daemon's update checks: it calls cycle once after a
// jitter derived from the binary's path, and then once every interval, one call at a time.
//
// Every wait is a timer on the clock, re-armed from the callback of the one before it; there is no
// goroutine of the scheduler's own between checks. A cycle runs on a goroutine the timer's callback
// starts, on a context derived from the Start context without its cancellation, which Stop
// cancels, and bounded by the cycle timeout.
//
// A cycle that returns an error matching daemon.ErrRestartRequired has installed a new binary: the
// scheduler ends with that error, even when Stop was called while it ran, and schedules nothing more.
// A cycle that panics is logged at Error and ends the scheduler with a *host.PanicError. Any other
// error is logged and the next check is scheduled as usual.
type scheduler struct {
	cycle func(ctx context.Context) error
	path  func() (string, error)

	name         string
	logger       *logging.Logger
	clock        clock.Clock
	cycleTimeout time.Duration

	// done closes once the scheduler has ended; err is written before it closes and read only after.
	done chan struct{}
	err  error

	// mu guards every field below.
	mu sync.Mutex
	// interval and autoApplyOn are the current Settings, as the constructor and reload set them.
	interval    time.Duration
	autoApplyOn bool
	// started is set by the first Start, stopped by Stop, ended once done is closed.
	started bool
	stopped bool
	ended   bool
	// checked is set once the first check has begun; lastCheck is when the latest one began.
	checked   bool
	lastCheck time.Time
	// running is set while a cycle runs.
	running bool
	// stopTimer stops the armed timer, and is nil while none is armed. gen counts the disarms: a
	// timer's callback carries the gen it was armed at, and does nothing when it finds another,
	// because its timer was disarmed after it fired.
	stopTimer func() bool
	gen       uint64
	// ctx is the parent of every cycle's context and cancel cancels it; both are set by Start.
	ctx    context.Context
	cancel context.CancelFunc
}

// newScheduler returns a scheduler that calls cycle on the schedule settings describe. path names the
// running binary, whose jitter delays the first check. settings is rejected when its Validate
// fails; a zero Interval means DefaultInterval.
func newScheduler(
	cycle func(ctx context.Context) error,
	path func() (string, error),
	settings Settings,
	opts ...ServiceOption,
) (*scheduler, error) {
	if cycle == nil {
		return nil, errors.New("selfupdate: nil cycle")
	}
	if path == nil {
		return nil, errors.New("selfupdate: nil path function")
	}
	if err := settings.Validate(); err != nil {
		return nil, err
	}
	settings = settings.withDefaults()

	s := &scheduler{
		cycle:        cycle,
		path:         path,
		name:         defaultName,
		logger:       logging.Default(),
		clock:        clock.System(),
		cycleTimeout: defaultCycleTimeout,
		done:         make(chan struct{}),
		interval:     settings.Interval,
		autoApplyOn:  settings.AutoApply,
	}
	for _, opt := range opts {
		if err := opt(s); err != nil {
			return nil, err
		}
	}

	return s, nil
}

// NewService returns the Service that keeps the binary cfg describes up to date on the schedule
// settings describes, recording each update it installs in machine. settingsOf maps the
// configuration a reload delivers to the Settings the Service takes from it. NewService refuses a nil
// machine or settingsOf, a cfg that fails Validate, Settings that fail Validate, and the error of any
// ServiceOption that rejects its argument.
//
// The first check waits for the jitter of the path cfg's Target resolves, and each check after it
// for the Interval. A check asks cfg's Source for the latest release of cfg's Channel, without the
// throttle of update's own background check, whose state the Service neither reads nor writes. What a
// check does is described on Service.
//
// cfg's BackupGuard must be machine: a nil BackupGuard is set to machine on the Service's own copy,
// and any other is refused. Every other update.Config the consumer uses for the same binary, such
// as the one behind its update command and its update check hooks, must carry machine as its
// BackupGuard too; without it, the check hook on Windows removes the backup of an update awaiting
// confirmation, and a rollback finds nothing to restore (ADR-0033).
func NewService[T any](
	cfg update.Config,
	machine *Machine,
	settings Settings,
	settingsOf func(T) Settings,
	opts ...ServiceOption,
) (*Service[T], error) {
	if machine == nil {
		return nil, errors.New("selfupdate: nil machine")
	}
	if settingsOf == nil {
		return nil, errors.New("selfupdate: nil settings function")
	}
	switch guard := cfg.BackupGuard.(type) {
	case nil:
		cfg.BackupGuard = machine
	case *Machine:
		if guard != machine {
			return nil, errors.New("selfupdate: update.Config.BackupGuard is another Machine")
		}
	default:
		return nil, fmt.Errorf("selfupdate: update.Config.BackupGuard is a %T, not the Machine", guard)
	}
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("selfupdate: %w", err)
	}

	c := &cycle{cfg: cfg, machine: machine, install: configApply}
	sched, err := newScheduler(c.run, cfg.Target, settings, opts...)
	if err != nil {
		return nil, err
	}
	c.sched = sched

	return &Service[T]{
		sched:      sched,
		check:      c,
		settingsOf: settingsOf,
		release:    version.IsRelease(cfg.Version),
		version:    cfg.Version,
		idleDone:   make(chan struct{}),
	}, nil
}

// Name returns the scheduler's name, "selfupdate" unless WithName set another.
func (s *scheduler) Name() string { return s.name }

// Start schedules the first check after the jitter of the binary's path and returns. A path that
// cannot be resolved is logged and the first check is not delayed. Start returns an error when the
// scheduler was already started, and one wrapping context.Canceled when Stop came first.
func (s *scheduler) Start(ctx context.Context) error {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return fmt.Errorf("selfupdate: %q: %w", s.name, errServiceStarted)
	}
	s.started = true
	if s.stopped {
		s.mu.Unlock()
		return s.stoppedBeforeStart()
	}
	s.ctx, s.cancel = context.WithCancel(context.WithoutCancel(ctx))
	interval := s.interval
	s.mu.Unlock()

	delay := s.firstDelay(ctx, interval)

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return s.stoppedBeforeStart()
	}
	s.arm(delay)
	s.logger.LogAttrs(ctx, slog.LevelDebug, msgScheduled,
		slog.String("service", s.name), slog.Duration("delay", delay), slog.Duration("interval", interval))

	return nil
}

// Done is closed once the scheduler has ended: after Stop, once an in-flight cycle has returned, or
// after a cycle that requires a restart or panicked.
func (s *scheduler) Done() <-chan struct{} { return s.done }

// Err returns, once Done is closed, the error of the cycle that ended the scheduler: one matching
// daemon.ErrRestartRequired, or a *host.PanicError. It is nil for a scheduler Stop ended, and nil
// before Done closes.
func (s *scheduler) Err() error {
	select {
	case <-s.done:
		return s.err
	default:
		return nil
	}
}

// Stop cancels the armed timer and the context of every cycle, and waits for an in-flight cycle to
// return. It returns ctx's error when ctx is done first, leaving the cycle to finish on its own.
// Stop before Start returns nil and leaves the scheduler never started.
func (s *scheduler) Stop(ctx context.Context) error {
	s.mu.Lock()
	s.stopped = true
	if !s.started {
		s.mu.Unlock()
		return nil
	}
	if s.cancel != nil {
		s.cancel()
	}
	if !s.running {
		s.end(nil)
	}
	s.mu.Unlock()

	select {
	case <-s.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// reload applies settings. AutoApply takes effect at once. A new valid Interval moves a check that
// is waiting to the last check plus the new Interval, or to now when that has passed; the first
// check, which waits for the jitter, does not move, and a check in flight schedules the next with
// the new Interval when it returns. An Interval that fails Validate is logged and the current one
// kept. reload never fails.
func (s *scheduler) reload(ctx context.Context, settings Settings) {
	invalid := settings.Validate()
	interval := settings.withDefaults().Interval

	s.mu.Lock()
	s.autoApplyOn = settings.AutoApply
	current := s.interval
	if invalid == nil && interval != s.interval {
		s.interval = interval
		if s.started && s.checked && !s.running && !s.stopped && !s.ended {
			s.disarm()
			s.arm(s.untilNext())
		}
	}
	s.mu.Unlock()

	if invalid != nil {
		s.logger.LogAttrs(ctx, slog.LevelWarn, msgReloadRejected,
			slog.String("service", s.name), slog.Duration("interval", current), slog.Any("err", invalid))
	}
}

// autoApply reports whether a check that finds a newer release installs it.
func (s *scheduler) autoApply() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.autoApplyOn
}

// firstDelay returns the jitter of the binary's path for interval, or 0 when path fails.
func (s *scheduler) firstDelay(ctx context.Context, interval time.Duration) time.Duration {
	p, err := s.path()
	if err != nil {
		s.logger.LogAttrs(ctx, slog.LevelWarn, msgPathUnresolved, slog.String("service", s.name), slog.Any("err", err))
		return 0
	}
	return jitter(p, interval)
}

// fire is the callback of the timer numbered gen. Unless that timer was disarmed after it fired, it
// marks a cycle running, under mu, and hands the cycle to a goroutine of its own, which schedules
// the next once the cycle returns.
//
// fire returns without waiting for the cycle, so a clock whose AfterFunc runs its callback
// synchronously, inside the call that moves its time, is not held by a cycle that waits on that
// same clock, on Stop or on reload. The cycle is marked running before fire returns, so a Stop
// that follows the callback finds it running and waits for it instead of ending the scheduler under
// it, and lastCheck reads the clock while the callback runs, at the timer's deadline.
func (s *scheduler) fire(gen uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if gen != s.gen || s.running || s.stopped || s.ended {
		return
	}
	s.stopTimer = nil
	s.running = true
	s.checked = true
	s.lastCheck = s.clock.Now()
	parent := s.ctx

	go func() {
		timedOut, err := s.runCycle(parent)
		s.finishCycle(context.WithoutCancel(parent), timedOut, err)
	}()
}

// runCycle calls cycle on a context derived from parent that ends once the cycle timeout has
// elapsed on the clock, with context.DeadlineExceeded as its cause. It reports whether that
// timeout ended the context, and what cycle returned, or a *host.PanicError when it panicked.
func (s *scheduler) runCycle(parent context.Context) (timedOut bool, err error) {
	ctx, cancel := context.WithCancelCause(parent)
	stopTimeout := s.clock.AfterFunc(s.cycleTimeout, func() { cancel(context.DeadlineExceeded) })
	defer func() {
		if v := recover(); v != nil {
			err = &host.PanicError{Member: s.name, Value: v, Stack: debug.Stack()}
		}
		stopTimeout()
		timedOut = errors.Is(context.Cause(ctx), context.DeadlineExceeded)
		cancel(context.Canceled)
	}()

	err = s.cycle(ctx)
	return timedOut, err
}

// finishCycle ends the scheduler after a cycle that requires a restart or panicked, or that ran while
// Stop was called, and otherwise logs a failed cycle and schedules the next. It logs before it
// ends the scheduler or arms the timer, so the record precedes whatever the scheduler does next. ctx
// carries the values the records are written under.
func (s *scheduler) finishCycle(ctx context.Context, timedOut bool, err error) {
	var panicErr *host.PanicError
	restart := errors.Is(err, daemon.ErrRestartRequired)
	panicked := errors.As(err, &panicErr)

	s.mu.Lock()
	defer s.mu.Unlock()
	s.running = false

	serviceAttr := slog.String("service", s.name)
	switch {
	case panicked:
		s.logger.LogAttrs(ctx, slog.LevelError, msgCheckPanicked, serviceAttr, slog.Any("err", urlredact.Error(err)))
		s.end(err)
	case restart:
		s.logger.LogAttrs(ctx, slog.LevelInfo, msgRestartRequired, serviceAttr, slog.Any("err", urlredact.Error(err)))
		s.end(err)
	case s.stopped:
		s.end(nil)
	default:
		switch {
		case timedOut:
			s.logger.LogAttrs(ctx, slog.LevelWarn, msgCycleTimedOut,
				serviceAttr, slog.Duration("timeout", s.cycleTimeout), slog.Any("err", urlredact.Error(err)))
		case err != nil:
			s.logger.LogAttrs(ctx, slog.LevelWarn, msgCycleFailed, serviceAttr, slog.Any("err", urlredact.Error(err)))
		}
		s.arm(s.untilNext())
	}
}

// untilNext returns the time from now to the last check plus the interval, or 0 when that has
// passed. The caller holds mu.
func (s *scheduler) untilNext() time.Duration {
	return max(s.lastCheck.Add(s.interval).Sub(s.clock.Now()), 0)
}

// arm arms the timer that fires the next check after d; its callback carries the current gen. The
// caller holds mu, and no timer is armed: arm is called at Start, after disarm, or once the cycle the
// last timer fired has returned. Timers armed between two disarms share a gen, and every one of them
// but the last has already fired.
func (s *scheduler) arm(d time.Duration) {
	gen := s.gen
	s.stopTimer = s.clock.AfterFunc(d, func() { s.fire(gen) })
}

// disarm stops the armed timer, if any, and moves gen on, so that a callback of it that has
// already fired does nothing. The caller holds mu.
func (s *scheduler) disarm() {
	s.gen++
	if s.stopTimer != nil {
		s.stopTimer()
		s.stopTimer = nil
	}
}

// end ends the scheduler with err, unless it has already ended: it disarms the timer, cancels the
// context of every cycle and closes done. The caller holds mu.
func (s *scheduler) end(err error) {
	if s.ended {
		return
	}
	s.ended = true
	s.disarm()
	if s.cancel != nil {
		s.cancel()
	}
	s.err = err
	close(s.done)
}

// stoppedBeforeStart is what Start returns on a scheduler Stop reached first. It wraps
// context.Canceled, which the Host takes as the end of the start phase, not a start failure.
func (s *scheduler) stoppedBeforeStart() error {
	return fmt.Errorf("selfupdate: %q: stopped before it started: %w", s.name, context.Canceled)
}
