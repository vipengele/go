package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"go.vipengele.org/cli/spec"
	"go.vipengele.org/cli/spec/paths"
	"go.vipengele.org/commons/clock"
	"go.vipengele.org/commons/execctx"
	"go.vipengele.org/commons/logging"
	"go.vipengele.org/daemon/systemd"
	"go.vipengele.org/httpserver/health"
)

// defaultGrace is the grace period when WithGrace is not given.
const defaultGrace = 10 * time.Second

// defaultStartTimeout is the start timeout when WithStartTimeout is not given.
const defaultStartTimeout = 30 * time.Second

// Supervisor starts a fixed set of Runners together and stops them together. Build one with New.
type Supervisor struct {
	// runners is in start order: ascending Order, ties in the order given to New.
	runners      []Runner
	grace        time.Duration
	startTimeout time.Duration
	policy       PanicPolicy

	// serviceName is the service name of the run's execution context, "" when WithServiceName was
	// not given.
	serviceName string

	// clock is what the start, stop and reload contexts measure their deadlines against.
	clock clock.Clock

	// logger is the logger given to WithLogger, nil when none was; log is what Run resolved from
	// it.
	logger *logging.Logger
	log    *logging.Logger

	// instance, when set, is the instance lock Run holds while any Runner may be running.
	instance *instanceLock

	// health is the registry New registers the health checks in, or nil.
	health *health.Health

	// feed is the state of the run the health checks read.
	feed feed

	// ran is set by the first Run; a second Run reports ErrAlreadyRan.
	ran atomic.Bool

	// newStartContext returns the context handed to every Start and the function that releases
	// it. It carries the values and the cancellation of parent and bounds the start phase by the
	// start timeout.
	newStartContext func(parent context.Context) (context.Context, context.CancelFunc)

	// newStopContext returns the context handed to Stop and the function that releases it. It
	// bounds the stop phase by the grace period and keeps the execution node of parent without its
	// cancellation.
	newStopContext func(parent context.Context) (context.Context, context.CancelFunc)

	// ready is the callback WithReady registered, called once per Run as the waiting loop is first
	// entered; it does nothing without WithReady.
	ready func()

	// systemd is the lookup WithSystemd gave, read for the systemd notification protocol; Run
	// notifies nothing while it is nil.
	systemd func(key string) (string, bool)

	// watchdog is the systemd watchdog Run arms after READY=1 and disarms as the stop phase begins.
	watchdog watchdog

	// waiting is called each time Run starts waiting for shutdown while every Runner is running.
	waiting func()

	// reload, when set, is the configuration reload WithReload installed.
	reload *reloadHook

	// updateGuard, when set, is the update guard WithUpdateGuard installed: Run calls its Boot
	// before the first Start and its Confirm once after the ready notifications.
	updateGuard UpdateGuard

	// observers are the Observers WithObserver added, in the order given.
	observers []Observer

	// newReloadContext returns the context handed to one reload round and the function that
	// releases it. It carries the values and the cancellation of parent and bounds the round by the
	// start timeout.
	newReloadContext func(parent context.Context) (context.Context, context.CancelFunc)

	// notify and unnotify subscribe a channel to signals and cancel the subscription.
	notify   func(c chan<- os.Signal, sig ...os.Signal)
	unnotify func(c chan<- os.Signal)

	// windowsService is set by WithWindowsService: Run asks isWindowsService whether the process
	// runs under the Windows service control manager and, when it does, serves the whole run as
	// the service through runWindowsService.
	windowsService    bool
	isWindowsService  func() (bool, error)
	runWindowsService func(execute scmExecute) error

	// serviceReady is called once per Run, beside the systemd READY=1; under the Windows service
	// control manager it has the running status reported, and otherwise it does nothing.
	serviceReady func()
}

// New returns a Supervisor for runners. It rejects an empty list, a nil Runner, a Runner whose
// name is blank, two Runners with the same name, and an Option that fails. The slice is copied, so
// the caller may reuse it.
func New(runners []Runner, opts ...Option) (*Supervisor, error) {
	if len(runners) == 0 {
		return nil, errors.New("daemon: no runners")
	}

	seen := make(map[string]int, len(runners))
	for i, r := range runners {
		if r == nil {
			return nil, fmt.Errorf("daemon: runner %d is nil", i)
		}
		name := r.Name()
		if strings.TrimSpace(name) == "" {
			return nil, fmt.Errorf("daemon: runner %d has a blank name", i)
		}
		if first, dup := seen[name]; dup {
			return nil, fmt.Errorf("daemon: runners %d and %d share the name %q", first, i, name)
		}
		seen[name] = i
	}

	s := &Supervisor{
		runners:      slices.Clone(runners),
		grace:        defaultGrace,
		startTimeout: defaultStartTimeout,
		policy:       PanicFail,
		clock:        clock.System(),
		ready:        func() {},
		waiting:      func() {},
		serviceReady: func() {},
	}
	slices.SortStableFunc(s.runners, func(a, b Runner) int { return cmp.Compare(orderOf(a), orderOf(b)) })
	for _, opt := range opts {
		if opt == nil {
			return nil, errors.New("daemon: nil option")
		}
		if err := opt(s); err != nil {
			return nil, err
		}
	}

	if s.updateGuard != nil && len(s.observers) > 0 {
		s.updateGuard = observedGuard{g: s.updateGuard, s: s}
	}

	clk, startTimeout, grace := s.clock, s.startTimeout, s.grace
	s.newStartContext = func(parent context.Context) (context.Context, context.CancelFunc) {
		return withDeadline(clk, parent, startTimeout)
	}
	s.newReloadContext = s.newStartContext
	s.notify, s.unnotify = signal.Notify, signal.Stop
	s.isWindowsService, s.runWindowsService = hostIsWindowsService, hostRunWindowsService
	s.newStopContext = func(parent context.Context) (context.Context, context.CancelFunc) {
		return withDeadline(clk, context.WithoutCancel(parent), grace)
	}
	s.feed.track(s.runners)
	if s.health != nil {
		if err := s.health.AddAll(s.checks()...); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// checks returns the health checks of the Supervisor: supervisor.live, supervisor.ready, and one
// Readiness check per HealthChecker Runner, in start order.
func (s *Supervisor) checks() []health.NamedCheck {
	checks := []health.NamedCheck{
		{Name: "supervisor.live", Check: func(context.Context) error { return s.feed.live() }, Kinds: []health.Kind{health.Liveness}},
		{Name: "supervisor.ready", Check: func(context.Context) error { return s.feed.ready() }, Kinds: []health.Kind{health.Readiness}},
	}
	for _, r := range s.runners {
		hc, ok := r.(HealthChecker)
		if !ok {
			continue
		}
		name := r.Name()
		checks = append(checks, health.NamedCheck{
			Name: name,
			Check: func(ctx context.Context) error {
				if err := s.feed.running(name); err != nil {
					return err
				}
				return hc.CheckHealth(ctx)
			},
			Kinds: []health.Kind{health.Readiness},
		})
	}
	return checks
}

// Run starts every Runner, waits until shutdown begins and blocks until they have all been stopped.
//
// The start phase calls each Runner's Start in start order, ascending Order, and waits for it to
// return before calling the next. Every Start shares one context, which carries the values and the
// cancellation of ctx and is cancelled when the start phase ends. The whole phase is bounded by
// the start timeout. A Start that returns an error or panics is a start failure; a Start still
// running when the timeout expires is ErrStartTimeout naming it; ctx cancelled during the phase
// ends it without a failure. In each case no further Start is called and shutdown begins.
//
// Once every Runner has started, Run waits until ctx is done or a Runner exits, which its Done
// reports. An exit before shutdown is the failure that begins it: ErrRunnerExited when Err is nil,
// otherwise Err naming the Runner. Under PanicIsolate an exit whose Err is a *PanicError is
// recorded instead and Run keeps waiting with the other Runners still running, even once every
// Runner has exited so.
//
// A panic in Start, Stop or Err is recovered in the goroutine that called it and becomes a
// *PanicError naming the Runner; it is never re-raised. A panic in Start is a start failure under
// either policy, and a panic in Stop is a stop problem.
//
// The whole shutdown shares one grace period. Each Runner whose Start was called is stopped in
// turn, in reverse start order: Run calls its Stop exactly once and waits for Stop to return and
// then for Done to close, or, for a Runner whose Start has not returned, for Start to return. A
// Stop that returns is never taken as the Runner having exited. A Stop that returns an error, or
// a Stop, Done or Start still pending when the grace period ends, is reported as ErrStopTimeout
// naming the Runner, and a Stop that panics as its *PanicError; the Runners after it are still
// stopped, but once the grace period has ended Run no longer waits for them. An abandoned Stop or
// Start may still be running when Run returns.
//
// Run returns nil when ctx is cancelled and every Runner stops cleanly. Otherwise it returns,
// joined with errors.Join, the failure that began shutdown first, then each panic exit isolated
// under PanicIsolate in start order, then each stop problem in stop order. A Runner's exit during
// shutdown with an Err wrapping context.Canceled is not a problem and is dropped; any other Err is
// a stop problem.
//
// With WithInstanceLock, Run takes the instance lock before the first Start and releases it as it
// returns, once every Runner has been stopped or, at the end of the grace period, abandoned. A
// lock that cannot be taken is returned as AcquireInstance reports it, an *AlreadyRunningError
// while another instance holds it, and no Runner is started.
//
// With WithReload, Run subscribes to SIGHUP once the instance lock, if any, is held and before the
// first Start, and cancels the subscription as it returns, after the stop phase, so a SIGHUP during
// start or shutdown never ends the process. Each SIGHUP Run receives while waiting begins one
// reload round; one received during the start phase begins a round once Run starts waiting, one
// received during shutdown is dropped, and any number received during a round begin one more. A
// round's failure, a Reload that returns an error, panics or overruns the round's deadline, is the
// failure that begins shutdown, as a start failure is; see WithReload.
//
// With WithSystemd, Run sends READY=1 to systemd right after the callback of WithReady, arms the
// systemd watchdog after it, disarms the watchdog as the stop phase begins and then sends
// STOPPING=1; see WithSystemd. A notification that fails is logged and never changes what Run
// returns.
//
// With WithUpdateGuard, Run calls the guard's Boot once the instance lock, if any, is held and the
// SIGHUP subscription, if any, is made, before the first Start. A Boot that fails is returned
// wrapped as "daemon: update guard boot:", and a Boot that reports a rollback makes Run return an
// error wrapping ErrRestartRequired, for which RestartRequested is true; in both cases no Runner is
// started and no systemd notification is sent. Run calls the guard's Confirm once, after the
// callback of WithReady, READY=1 and the running status of the Windows service control manager,
// and logs its error without ending the run; see WithUpdateGuard.
//
// With WithObserver, Run gives each Observer the Events of each Runner's start, stop and failure,
// of each reload round and of the update guard's Boot and Confirm; see Observer and EventKind. A
// panicking Observer never changes what Run returns. Observe gets the run's context, except in the
// stop phase, where it gets the grace period's context, which never reports the run's cancellation
// and is cancelled when the grace period ends. Observe is synchronous, so one that blocks delays
// Run whatever its context, and its time counts against the deadline of the phase that gives the
// event, so a later check of that deadline can make Run return ErrStartTimeout, ErrReloadTimeout
// or ErrStopTimeout.
//
// With WithWindowsService, when the process runs under the Windows service control manager, all
// of the above runs as the service, with the Stop and Shutdown controls of the manager taking the
// place of a cancelled ctx, and Run returns what it would return outside it once the service has
// stopped. An error finding out whether the manager started the process is returned wrapped as
// "daemon: windows service:", with no Runner started; so is an error of the manager's dispatcher,
// joined after the run's error when the run took place; see WithWindowsService.
//
// The Runners run under a child of the process's static root, started by execctx.Start, and hold no
// Correlation ID whatever ctx holds. Run does not start that root: a main that does not run its
// commands through go.vipengele.org/cli/core calls execctx.Start before Run. With no root started,
// they run under a child of the execution context ctx holds, and share its Correlation ID.
//
// Run may be called once; a second call returns ErrAlreadyRan, even when the first returned
// without starting a Runner, and under WithWindowsService returns it without going to the service
// control manager.
func (s *Supervisor) Run(ctx context.Context) error {
	if !s.ran.CompareAndSwap(false, true) {
		return ErrAlreadyRan
	}
	if s.windowsService {
		service, err := s.isWindowsService()
		if err != nil {
			return fmt.Errorf("daemon: windows service: %w", err)
		}
		if service {
			return s.runUnderSCM(ctx)
		}
	}
	return s.run(ctx)
}

// run is the body of Run, served as the service under the Windows service control manager. It
// runs under one execution context, which every Runner's Start context holds.
//
// That context is a child of the static root rather than of the node ctx holds: a Runner outlives
// any operation, so under a command's node everything it does would share the command's
// Correlation ID for the life of the process. The Supervisor never starts the root, which belongs
// to the process's entry point; without one it runs under a child of ctx's node.
func (s *Supervisor) run(ctx context.Context) error {
	name := execctx.WithServiceName(s.serviceName)
	// rooted tells a root that is not started from a Runner's error that wraps ErrNotStarted,
	// which must not run the Runners a second time.
	rooted := false
	err := execctx.ExecuteRoot(ctx, func(ctx context.Context) error {
		rooted = true
		return s.runNode(ctx)
	}, name)
	if !rooted {
		return execctx.Execute(ctx, s.runNode, name)
	}
	return err
}

// runNode runs the Supervisor with ctx, which holds the run's execution context.
func (s *Supervisor) runNode(ctx context.Context) error {
	defer s.feed.setPhase(phaseStopped)

	s.log = s.logger
	if s.log == nil {
		s.log = logging.Default()
	}

	if s.instance != nil {
		in, err := AcquireInstance(s.instance.id, s.instance.opts)
		if err != nil {
			return err
		}
		// Deferred, so the lock is released only after the stop phase below has ended.
		defer in.Release()
	}

	// hangup stays nil without WithReload, so its case in wait never fires. Its capacity of one
	// coalesces the SIGHUPs that arrive while a round runs into one more round.
	var hangup chan os.Signal
	if s.reload != nil {
		hangup = make(chan os.Signal, 1)
		s.notify(hangup, syscall.SIGHUP)
		// Deferred, so the subscription is cancelled only after the stop phase below has ended.
		defer s.unnotify(hangup)
	}

	if err := s.bootUpdate(ctx); err != nil {
		return err
	}

	runs, failure, complete := s.start(ctx)
	if complete {
		s.feed.setPhase(phaseRunning)
		failure = s.wait(ctx, runs, hangup)
	}
	s.feed.setPhase(phaseStopping)
	s.watchdog.disarm()
	s.notifySystemd(ctx, systemd.Stopping)

	stopCtx, cancel := s.newStopContext(ctx)
	defer cancel()

	errs := []error{failure}
	for _, l := range runs {
		errs = append(errs, l.isolated)
	}
	for _, l := range slices.Backward(runs) {
		errs = append(errs, l.stop(stopCtx, s.log)...)
	}
	return errors.Join(errs...)
}

// The messages of the records Run logs through the Supervisor's logger. Every record about a Runner
// names it under the attribute "runner"; the two records that end a reload round are about the
// round, not one Runner. Each error Run returns is logged once, as it is found: at
// Warn as msgStopTimedOut for a Stop that returns an error and for a Stop or Runner still pending
// when the grace period ends, and otherwise at Error, as msgPanicked when it carries a *PanicError
// and with the message of its event when not. A panic exit isolated under PanicIsolate is logged
// when it happens. Warn and Error records carry the
// error under the attribute "err", its URL credentials stripped by redactURLs. msgStarted and msgStopped, at Info, are logged for a Runner
// whose Start returned nil and for one whose Done then closed in the stop phase without a problem.
//
// A reload round ends with one record, or none when Run's context ends it: msgReloadRejected at
// Warn, with no "runner" and the load's error under "err", for a configuration the load failed to
// produce; msgReloadApplied at Info, with the names of the Runners whose Reload took it under
// "runners", once every Runner offered it has taken it; or the Error record of the Reload failure
// that begins shutdown, msgReloadFailed or msgPanicked, naming its Runner.
const (
	msgStarted        = "runner started"
	msgStopped        = "runner stopped"
	msgStartFailed    = "runner start failed"
	msgExited         = "runner exited"
	msgPanicked       = "runner panicked"
	msgStopTimedOut   = "runner stop timed out"
	msgReloadFailed   = "runner reload failed"
	msgReloadRejected = "reload rejected"
	msgReloadApplied  = "reload applied"
)

// The messages of the records about the systemd notification protocol of WithSystemd and
// UseSystemd, both at Warn with no "runner" and the error under "err": msgNotifyFailed, with the
// state that was not sent under "state", for a notification that failed, and msgWatchdogDisabled for
// a watchdog setting that cannot be parsed. Nothing is logged when the process runs outside systemd.
const (
	msgNotifyFailed     = "systemd notify failed"
	msgWatchdogDisabled = "systemd watchdog disabled"
)

// notifySystemd sends state to systemd when WithSystemd was given, and logs a failure to send it.
func (s *Supervisor) notifySystemd(ctx context.Context, state string) {
	if s.systemd != nil {
		notifySystemd(ctx, s.systemd, s.log, state)
	}
}

// armWatchdog arms the systemd watchdog when WithSystemd was given, on the Supervisor's clock.
func (s *Supervisor) armWatchdog(ctx context.Context) {
	if s.systemd != nil {
		s.watchdog.armSystemd(ctx, s.systemd, s.log, s.clock, s.live)
	}
}

// notifySystemd sends state to systemd, found through lookup, and logs a failure to send it.
func notifySystemd(ctx context.Context, lookup func(string) (string, bool), log *logging.Logger, state string) {
	if _, err := systemd.Notify(lookup, state); err != nil {
		log.LogAttrs(ctx, slog.LevelWarn, msgNotifyFailed, slog.String("state", state), slog.Any("err", err))
	}
}

// armSystemd arms w when systemd, found through lookup, expects pings: a tick at once and then
// every half of the interval it reports, on clk, each pinging only when live reports true. Half the
// interval is the target the ticks are scheduled for, not a deadline: a tick, the liveness
// snapshot plus the WATCHDOG=1 write, that runs past it starts the next tick as soon as it
// finishes, so its ping is late against that schedule by the overrun. The write alone is bounded
// at the one second systemd.Notify puts on it (notifyTimeout). systemd restarts the process only
// when the time since the preceding accepted ping exceeds the whole interval. A watchdog setting
// that cannot be parsed is logged and arms nothing.
func (w *watchdog) armSystemd(ctx context.Context, lookup func(string) (string, bool), log *logging.Logger,
	clk clock.Clock, live func(context.Context) bool,
) {
	interval, enabled, err := systemd.WatchdogInterval(lookup)
	if err != nil {
		log.LogAttrs(ctx, slog.LevelWarn, msgWatchdogDisabled, slog.Any("err", err))
		return
	}
	if !enabled {
		return
	}
	// The watchdog outlives the run's cancellation, which only disarms it at the stop phase, but
	// keeps the execution node so what a check or a failed ping logs belongs to the run.
	wctx := context.WithoutCancel(ctx)
	w.arm(clk, interval/2, func() bool { return live(wctx) }, func() {
		notifySystemd(wctx, lookup, log, systemd.Watchdog)
	})
}

// live reports whether every Liveness check of the Health passes, each under the Health's check
// timeout, and true without a Health.
func (s *Supervisor) live(ctx context.Context) bool {
	if s.health == nil {
		return true
	}
	return s.health.SnapshotOf(ctx, health.Liveness).Live
}

// watchdog is the systemd watchdog timer. stop cancels the armed tick, and stopped, once set by
// disarm, keeps every tick from pinging or arming the next, including a tick whose live was
// already running when disarm was called.
type watchdog struct {
	mu      sync.Mutex
	stop    func() bool
	stopped bool
}

// arm has clk call tick at once and then every period: each tick asks live, outside the lock so
// that a slow check never holds up disarm, then pings when it reports true and arms the next
// tick, both under the lock and only while the watchdog is not stopped. The next tick falls one
// period after the start of this one, so the time live takes does not stretch the interval
// between pings; a check that outlives the period arms the next tick at once, and its ping is
// late by as much as the check overran.
func (w *watchdog) arm(clk clock.Clock, period time.Duration, live func() bool, ping func()) {
	var tick func()
	tick = func() {
		w.mu.Lock()
		stopped := w.stopped
		w.mu.Unlock()
		if stopped {
			return
		}
		start := clk.Now()
		ok := live()

		w.mu.Lock()
		defer w.mu.Unlock()
		if w.stopped {
			return
		}
		if ok {
			ping()
		}
		w.stop = clk.AfterFunc(max(period-clk.Now().Sub(start), 0), tick)
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped {
		return
	}
	// The first tick runs at once, so the first ping is due no later than its check takes, not
	// one period plus that.
	w.stop = clk.AfterFunc(0, tick)
}

// disarm stops the watchdog for good. Once it returns no tick pings or arms another. It does
// nothing more on a watchdog that was never armed.
func (w *watchdog) disarm() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.stopped = true
	if w.stop != nil {
		w.stop()
		// A stopped watchdog never re-arms; dropping the stop func releases the run context
		// its timer closure holds.
		w.stop = nil
	}
}

// logRunner logs msg at level about the Runner called name, with err when it is not nil.
func logRunner(ctx context.Context, log *logging.Logger, level slog.Level, msg, name string, err error) {
	if err == nil {
		log.LogAttrs(ctx, level, msg, slog.String("runner", name))
		return
	}
	log.LogAttrs(ctx, level, msg, slog.String("runner", name), slog.Any("err", redactURLs(err)))
}

// logProblem logs err, a problem of the Runner called name, at Error: as msgPanicked when it
// carries a *PanicError, and with msg otherwise. It returns err.
func logProblem(ctx context.Context, log *logging.Logger, msg, name string, err error) error {
	var pe *PanicError
	if errors.As(err, &pe) {
		msg = msgPanicked
	}
	logRunner(ctx, log, slog.LevelError, msg, name, err)
	return err
}

// instanceLock names the instance lock a Supervisor holds while it runs.
type instanceLock struct {
	id   spec.Identity
	opts paths.Options
}

// start runs the start phase. It returns every Runner whose Start it called, in start order, the
// failure that ends the phase early, and whether every Runner started.
func (s *Supervisor) start(ctx context.Context) (runs []*launched, failure error, complete bool) {
	s.feed.setPhase(phaseStarting)
	startCtx, cancel := s.newStartContext(ctx)
	defer cancel()

	runs = make([]*launched, 0, len(s.runners))
	for _, r := range s.runners {
		if startCtx.Err() != nil {
			return runs, s.interrupted(ctx, r.Name(), ""), false
		}
		l := &launched{runner: r, name: r.Name(), state: starting, result: make(chan outcome, 1), observe: s.observe}
		runs = append(runs, l)
		s.feed.setRunner(l.name, runnerStarting, nil)
		s.observe(ctx, Event{Kind: EventRunnerStarting, Runner: l.name})
		go func() { l.result <- guard(l.name, func() error { return r.Start(startCtx) }) }()

		select {
		case o := <-l.result:
			switch {
			case o.err == nil:
				l.running()
				s.feed.setRunner(l.name, runnerRunning, l.done)
				logRunner(ctx, s.log, slog.LevelInfo, msgStarted, l.name, nil)
				s.observe(ctx, Event{Kind: EventRunnerStarted, Runner: l.name})
			case !o.isPanic() && startCtx.Err() != nil && isContextErr(o.err):
				l.state = failed
				return runs, s.interrupted(ctx, l.name, l.name), false
			default:
				l.state = failed
				return runs, s.runnerFailed(ctx, l.name, logProblem(ctx, s.log, msgStartFailed, l.name, l.wrap(o))), false
			}
		case <-startCtx.Done():
			return runs, s.interrupted(ctx, l.name, l.name), false
		}
	}
	// A last Start that returns nil once the start context is done, as one that ignores its context
	// does when an Observer outlasts the start timeout, ends the phase as a deadline between two
	// Starts does: with both select arms ready the result can win, and accepting the start would
	// take Run to readiness after its deadline. The Runner is running, so the stop phase stops it.
	if startCtx.Err() != nil {
		return runs, s.interrupted(ctx, runs[len(runs)-1].name, ""), false
	}
	return runs, nil, true
}

// interrupted returns what ends a start phase whose context is done: nil when ctx, the context
// passed to Run, is done, and ErrStartTimeout otherwise, naming the Runner whose Start was running
// when name is not empty.
func interrupted(ctx context.Context, name string) error {
	switch {
	case ctx.Err() != nil:
		return nil
	case name == "":
		return fmt.Errorf("daemon: %w", ErrStartTimeout)
	default:
		return fmt.Errorf("daemon: runner %q: %w", name, ErrStartTimeout)
	}
}

// interrupted returns interrupted(ctx, name) and logs the start timeout it may return as a start
// failure of the Runner called runner, and gives it to the Observers as that Runner's failure: the
// one whose Start was running or, when the phase ended after a Start returned, the one whose Start
// is not called, or the last one when every Start was called.
func (s *Supervisor) interrupted(ctx context.Context, runner, name string) error {
	err := interrupted(ctx, name)
	if err == nil {
		return nil
	}
	return s.runnerFailed(ctx, runner, logProblem(ctx, s.log, msgStartFailed, runner, err))
}

// isContextErr reports whether err only reports the end of a context.
func isContextErr(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// wait blocks until shutdown begins: ctx is done, a running Runner exits in a way that fails it,
// or a reload round fails. It returns that failure, or nil when ctx began it. A panic exit under
// PanicIsolate is recorded on its Runner and does not end the wait. Each value received on hangup
// runs one reload round; a nil hangup never does. wait calls the ready callback once, before it
// first waits, and not again when it waits again after a reload round or an isolated panic exit.
func (s *Supervisor) wait(ctx context.Context, runs []*launched, hangup <-chan os.Signal) error {
	quit := make(chan struct{})
	defer close(quit)
	exited := make(chan *launched, len(runs))
	for _, l := range runs {
		go func() {
			select {
			case <-l.done:
				exited <- l
			case <-quit:
			}
		}()
	}

	// Outside the loop, so a loop re-entered after a reload round or an isolated panic exit never
	// calls it again, and before the first waiting call, so whatever observes waiting sees it done.
	s.ready()
	s.notifySystemd(ctx, systemd.Ready)
	s.serviceReady()
	s.armWatchdog(ctx)
	// After READY=1 and the running status, so a slow Confirm never delays either.
	s.confirmUpdate(ctx)
	for {
		s.waiting()
		select {
		case <-ctx.Done():
			return nil
		case <-hangup:
			if err := s.reloadRound(ctx, runs); err != nil || ctx.Err() != nil {
				return err
			}
		case l := <-exited:
			l.exited = true
			o := guard(l.name, l.runner.Err)
			if s.policy == PanicIsolate && o.isPanic() {
				l.isolated = s.runnerFailed(ctx, l.name, logProblem(ctx, s.log, msgExited, l.name, o.err))
				s.feed.setRunner(l.name, runnerIsolated, nil)
				continue
			}
			if o.err == nil {
				return s.runnerFailed(ctx, l.name, logProblem(ctx, s.log, msgExited, l.name, fmt.Errorf("daemon: runner %q: %w", l.name, ErrRunnerExited)))
			}
			return s.runnerFailed(ctx, l.name, logProblem(ctx, s.log, msgExited, l.name, l.wrap(o)))
		}
	}
}

// reloadRound loads the configuration once and offers it, in start order, to each Runner in runs
// that is still running and implements the configuration's Reloader. The load and every Reload
// share one context from newReloadContext, and each runs in its own goroutine that Run abandons
// when that context ends first. A load that fails, panics or is abandoned rejects the
// configuration and calls no Runner. reloadRound returns the failure of the first Reload that
// returns an error, panics or is abandoned, and offers it to no Runner after that one; it returns
// nil when every Runner offered the configuration took it and when ctx, the context passed to Run,
// ended the round. A Runner whose Reload is abandoned keeps its running state, so the stop phase
// stops it as any running Runner, and its Stop may run alongside the abandoned Reload.
func (s *Supervisor) reloadRound(ctx context.Context, runs []*launched) error {
	roundCtx, cancel := s.newReloadContext(ctx)
	defer cancel()

	s.observe(ctx, Event{Kind: EventReloadStarted})
	offer, err := s.loadConfig(roundCtx)
	if err != nil {
		if ctx.Err() == nil {
			s.log.LogAttrs(ctx, slog.LevelWarn, msgReloadRejected, slog.Any("err", redactURLs(err)))
			s.observe(ctx, Event{Kind: EventReloadRejected, Err: err})
		}
		return nil
	}

	reloaded := make([]string, 0, len(runs))
	for _, l := range runs {
		if !l.reloadable() || !s.reload.accepts(l.runner) {
			continue
		}
		if roundCtx.Err() != nil {
			return s.reloadInterrupted(ctx, l.name, "")
		}
		result := make(chan outcome, 1)
		go func() {
			result <- guard(l.name, func() error {
				_, err := offer(roundCtx, l.runner)
				return err
			})
		}()

		select {
		case o := <-result:
			switch {
			case o.err == nil:
				reloaded = append(reloaded, l.name)
			case !o.isPanic() && roundCtx.Err() != nil && isContextErr(o.err):
				return s.reloadInterrupted(ctx, l.name, l.name)
			default:
				return s.reloadFailed(ctx, l.name, logProblem(ctx, s.log, msgReloadFailed, l.name, l.wrap(o)))
			}
		case <-roundCtx.Done():
			return s.reloadInterrupted(ctx, l.name, l.name)
		}
	}
	s.log.LogAttrs(ctx, slog.LevelInfo, msgReloadApplied, slog.Any("runners", reloaded))
	s.observe(ctx, Event{Kind: EventReloadApplied, Runners: reloaded})
	return nil
}

// reloadFailed gives the Observers an EventReloadFailed of the Runner called name with err, and
// returns err.
func (s *Supervisor) reloadFailed(ctx context.Context, name string, err error) error {
	s.observe(ctx, Event{Kind: EventReloadFailed, Runner: name, Err: err})
	return err
}

// loadConfig calls the reload's load in its own goroutine and waits for it under ctx. A load that
// panics is reported as an error carrying the panic value; one still running when ctx is done is
// abandoned and reported with the context's error.
func (s *Supervisor) loadConfig(ctx context.Context) (offerFunc, error) {
	type loaded struct {
		offer offerFunc
		err   error
	}
	result := make(chan loaded, 1)
	go func() {
		defer func() {
			if v := recover(); v != nil {
				if cause, ok := v.(error); ok {
					result <- loaded{err: fmt.Errorf("daemon: reload load panicked: %w", cause)}
					return
				}
				result <- loaded{err: fmt.Errorf("daemon: reload load panicked: %v", v)}
			}
		}()
		offer, err := s.reload.load(ctx)
		if err != nil {
			err = fmt.Errorf("daemon: reload load: %w", err)
		}
		result <- loaded{offer: offer, err: err}
	}()

	select {
	case r := <-result:
		return r.offer, r.err
	case <-ctx.Done():
		return nil, fmt.Errorf("daemon: reload load: %w", ctx.Err())
	}
}

// reloadInterrupted returns what ends a reload round whose context is done: nil when ctx, the
// context passed to Run, is done, and otherwise ErrReloadTimeout, naming the Runner whose Reload
// was running when name is not empty. It logs the timeout as a reload failure of the Runner called
// runner, and gives it to the Observers as one: the one whose Reload was running or, when the round ended between two Reloads, the one
// whose Reload is not called.
func (s *Supervisor) reloadInterrupted(ctx context.Context, runner, name string) error {
	if ctx.Err() != nil {
		return nil
	}
	err := fmt.Errorf("daemon: %w", ErrReloadTimeout)
	if name != "" {
		err = fmt.Errorf("daemon: runner %q: %w", name, ErrReloadTimeout)
	}
	return s.reloadFailed(ctx, runner, logProblem(ctx, s.log, msgReloadFailed, runner, err))
}

// outcome is what a Runner's Start, Stop or Err came to: the error it returned, or, with panicked
// set, the *PanicError recovered from it.
type outcome struct {
	err      error
	panicked bool
}

// isPanic reports whether the outcome is a recovered panic or an error carrying a *PanicError.
func (o outcome) isPanic() bool {
	var pe *PanicError
	return o.panicked || errors.As(o.err, &pe)
}

// guard calls f, a method of the Runner called name, and returns its outcome. A panic in f is
// recovered into a *PanicError carrying the panic value and the stack of the panicking goroutine,
// so guard must run in the goroutine that calls f.
func guard(name string, f func() error) (o outcome) {
	defer func() {
		if v := recover(); v != nil {
			o = outcome{err: &PanicError{Runner: name, Value: v, Stack: debug.Stack()}, panicked: true}
		}
	}()
	return outcome{err: f()}
}

// startState is how far a launched Runner's Start got.
type startState int

const (
	// starting is a Start that has not returned.
	starting startState = iota
	// running is a Start that returned nil: the Runner is running until Done closes.
	running
	// failed is a Start that returned an error or panicked: the Runner never ran.
	failed
)

// launched is one Runner whose Start Run has called. Its fields other than result are read and
// written only by the goroutine running Run.
type launched struct {
	runner Runner
	name   string
	state  startState

	// result receives what Start came to. Its capacity of one means the Start goroutine never
	// blocks on it, even once Run has stopped listening.
	result chan outcome

	// done is the Runner's Done, set once it is running.
	done <-chan struct{}

	// exited records that Run has seen done close before shutdown and dealt with the exit.
	exited bool

	// isolated is the *PanicError of a panic exit before shutdown under PanicIsolate.
	isolated error

	// observe gives an Event to the Supervisor's Observers.
	observe func(ctx context.Context, e Event)
}

// failed gives the Observers an EventRunnerFailed of the Runner with err, and returns err.
func (l *launched) failed(ctx context.Context, err error) error {
	l.observe(ctx, Event{Kind: EventRunnerFailed, Runner: l.name, Err: err})
	return err
}

// running records that the Runner's Start returned nil.
func (l *launched) running() {
	l.state = running
	l.done = l.runner.Done()
}

// reloadable reports whether the Runner is running and has not exited, so it may be offered a
// reloaded configuration. A Runner whose Done has closed is not offered it even before wait has
// dealt with the exit.
func (l *launched) reloadable() bool {
	if l.state != running || l.exited {
		return false
	}
	select {
	case <-l.done:
		return false
	default:
		return true
	}
}

// wrap names the Runner in an error outcome. A panic, which already names the Runner, is returned
// as it is.
func (l *launched) wrap(o outcome) error {
	if o.isPanic() {
		return o.err
	}
	return fmt.Errorf("daemon: runner %q: %w", l.name, o.err)
}

// stop calls the Runner's Stop and waits, under ctx, for Stop to return and then for the Runner to
// finish: Done to close for a running Runner, Start to return for one still starting. It reports
// what went wrong, at most one problem with Stop per Runner: a Stop error as ErrStopTimeout with
// its cause, a Stop panic as its *PanicError, or a Stop or the Runner still pending when ctx is
// done as ErrStopTimeout; and the Runner's exit or late Start problem as itself. Once ctx is done
// it still calls Stop, but reports a timeout without waiting. It logs each problem it reports, and
// the late start and the stop of a Runner, through log, and gives each, and the call of Stop, to
// the Observers.
func (l *launched) stop(ctx context.Context, log *logging.Logger) []error {
	stopped := make(chan outcome, 1)
	l.observe(ctx, Event{Kind: EventRunnerStopping, Runner: l.name})
	go func() { stopped <- guard(l.name, func() error { return l.runner.Stop(ctx) }) }()

	if ctx.Err() != nil {
		return []error{l.timedOut(ctx, log, l.timeout())}
	}
	select {
	case o := <-stopped:
		switch {
		case o.panicked:
			problem := l.failed(ctx, logProblem(ctx, log, msgPanicked, l.name, o.err))
			return append([]error{problem}, l.finish(ctx, log, false)...)
		case o.err != nil:
			problem := fmt.Errorf("daemon: runner %q: %w: %w", l.name, ErrStopTimeout, o.err)
			return append([]error{l.timedOut(ctx, log, problem)}, l.finish(ctx, log, false)...)
		default:
			return l.finish(ctx, log, true)
		}
	case <-ctx.Done():
		return []error{l.timedOut(ctx, log, l.timeout())}
	}
}

// finish waits, under ctx, for a stopped Runner to finish and reports its problem: an exit Err
// other than the cancellation it was asked for, or a Start that returned late with an error other
// than the end of its context or panicked. A Runner whose late Start returned nil is waited for
// as a running one. When stopOK is set, Stop returned nil: a Runner still pending when ctx is done
// is reported as a timeout, and a Runner that finishes with no problem and no stopped event of its
// own (a Start that ended with a context error, a Start that failed or timed out, or an exit
// already reported) gets the EventRunnerStopped that closes the stop. It logs what it reports, and
// the late start and the stop of a Runner, through log, and gives each to the Observers.
func (l *launched) finish(ctx context.Context, log *logging.Logger, stopOK bool) []error {
	if l.state == starting {
		select {
		case o := <-l.result:
			if o.err != nil {
				l.state = failed
				if !o.isPanic() && isContextErr(o.err) {
					return l.closeStop(ctx, stopOK)
				}
				return []error{l.failed(ctx, logProblem(ctx, log, msgStartFailed, l.name, l.wrap(o)))}
			}
			l.running()
			logRunner(ctx, log, slog.LevelInfo, msgStarted, l.name, nil)
			l.observe(ctx, Event{Kind: EventRunnerStarted, Runner: l.name})
			// An Observe of the late started event may have outlasted the grace period.
			if ctx.Err() != nil {
				return l.pending(ctx, log, stopOK)
			}
		case <-ctx.Done():
			return l.pending(ctx, log, stopOK)
		}
	}
	if l.state != running || l.exited {
		return l.closeStop(ctx, stopOK)
	}
	select {
	case <-l.done:
		o := guard(l.name, l.runner.Err)
		if o.err == nil || (!o.isPanic() && errors.Is(o.err, context.Canceled)) {
			logRunner(ctx, log, slog.LevelInfo, msgStopped, l.name, nil)
			l.observe(ctx, Event{Kind: EventRunnerStopped, Runner: l.name})
			return nil
		}
		return []error{l.failed(ctx, logProblem(ctx, log, msgExited, l.name, l.wrap(o)))}
	case <-ctx.Done():
		return l.pending(ctx, log, stopOK)
	}
}

// closeStop gives the Observers the EventRunnerStopped that ends the stop of a Runner with nothing
// left to wait for, when stopOK is set; every other stop already ends with EventRunnerFailed.
func (l *launched) closeStop(ctx context.Context, stopOK bool) []error {
	if stopOK {
		l.observe(ctx, Event{Kind: EventRunnerStopped, Runner: l.name})
	}
	return nil
}

// pending reports and logs a Runner still pending when the grace period ended, when timeout is
// set.
func (l *launched) pending(ctx context.Context, log *logging.Logger, timeout bool) []error {
	if timeout {
		return []error{l.timedOut(ctx, log, l.timeout())}
	}
	return nil
}

// timedOut logs err, a stop problem of the Runner other than a panic, at Warn, gives it to the
// Observers and returns it.
func (l *launched) timedOut(ctx context.Context, log *logging.Logger, err error) error {
	logRunner(ctx, log, slog.LevelWarn, msgStopTimedOut, l.name, err)
	return l.failed(ctx, err)
}

// timeout reports that the Runner did not finish stopping within the grace period.
func (l *launched) timeout() error {
	return fmt.Errorf("daemon: runner %q: %w", l.name, ErrStopTimeout)
}

// runPhase is how far Run has got, as the health checks see it.
type runPhase int

const (
	// phaseIdle is a Supervisor whose Run has not begun.
	phaseIdle runPhase = iota
	// phaseStarting is the start phase.
	phaseStarting
	// phaseRunning is every Start returned and shutdown not begun.
	phaseRunning
	// phaseStopping is shutdown begun and Run not returned.
	phaseStopping
	// phaseStopped is Run returned.
	phaseStopped
)

// runnerPhase is how far one Runner has got, as the health checks see it.
type runnerPhase int

const (
	// runnerIdle is a Runner whose Start has not been called.
	runnerIdle runnerPhase = iota
	// runnerStarting is a Runner whose Start has been called and has not returned nil. A Start
	// that fails leaves the Runner in this phase: shutdown begins next, and from then on the checks
	// report the phase of the run, not of the Runner.
	runnerStarting
	// runnerRunning is a Runner whose Start returned nil. It stays in this phase when it exits:
	// exitPhase reads a closed Done as runnerExited.
	runnerRunning
	// runnerExited is a running Runner whose Done has closed. Only exitPhase reports it.
	runnerExited
	// runnerIsolated is a Runner whose panic exit was isolated under PanicIsolate.
	runnerIsolated
)

// String describes the phase for a failing check.
func (p runnerPhase) String() string {
	switch p {
	case runnerIdle:
		return "not started"
	case runnerStarting:
		return "starting"
	case runnerRunning:
		return "running"
	case runnerExited:
		return "exited"
	default:
		return "exited with a panic and is isolated"
	}
}

// feed is the state of a run that the health checks read. Run's goroutine writes it at each
// transition and any goroutine may read it; mu guards every field. It is kept apart from launched,
// whose fields Run's goroutine alone reads and writes.
type feed struct {
	mu      sync.Mutex
	phase   runPhase
	runners []runnerFeed
	index   map[string]int
}

// runnerFeed is one Runner in a feed. done is the Runner's Done, set while it is running.
type runnerFeed struct {
	name  string
	phase runnerPhase
	done  <-chan struct{}
}

// track sets the feed up for runners, in start order.
func (f *feed) track(runners []Runner) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runners = make([]runnerFeed, len(runners))
	f.index = make(map[string]int, len(runners))
	for i, r := range runners {
		f.runners[i] = runnerFeed{name: r.Name()}
		f.index[r.Name()] = i
	}
}

// setPhase publishes the phase of the run.
func (f *feed) setPhase(p runPhase) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.phase = p
}

// setRunner publishes the phase of the Runner called name, with its Done while it is running.
func (f *feed) setRunner(name string, p runnerPhase, done <-chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := &f.runners[f.index[name]]
	r.phase, r.done = p, done
}

// live is the supervisor.live check: it passes from the beginning of the start phase until Run
// returns, an isolated panic included.
func (f *feed) live() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch f.phase {
	case phaseIdle:
		return errors.New("daemon: supervisor has not started")
	case phaseStopped:
		return errors.New("daemon: supervisor has stopped")
	default:
		return nil
	}
}

// ready is the supervisor.ready check: it passes once every Start has returned while no Runner
// has exited or been isolated and shutdown has not begun. A Runner whose Done has closed counts as
// exited.
func (f *feed) ready() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch f.phase {
	case phaseIdle:
		return errors.New("daemon: supervisor has not started")
	case phaseStarting:
		for _, r := range f.runners {
			if r.phase == runnerStarting {
				return fmt.Errorf("daemon: supervisor is starting runner %q", r.name)
			}
		}
		return errors.New("daemon: supervisor is starting")
	case phaseStopping:
		return errors.New("daemon: supervisor is stopping")
	case phaseStopped:
		return errors.New("daemon: supervisor has stopped")
	}
	for _, r := range f.runners {
		if r.phase != runnerRunning || closed(r.done) {
			return fmt.Errorf("daemon: runner %q %v", r.name, r.exitPhase())
		}
	}
	return nil
}

// running returns nil when the Runner called name is running and shutdown has not begun, and an
// error saying why it is not otherwise.
func (f *feed) running(name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch f.phase {
	case phaseStopping:
		return fmt.Errorf("daemon: runner %q is not running: supervisor is stopping", name)
	case phaseStopped:
		return fmt.Errorf("daemon: runner %q is not running: supervisor has stopped", name)
	}
	r := f.runners[f.index[name]]
	if r.phase != runnerRunning || closed(r.done) {
		return fmt.Errorf("daemon: runner %q is not running: %v", name, r.exitPhase())
	}
	return nil
}

// exitPhase is the phase of r, taking a running Runner whose Done has closed as exited.
func (r runnerFeed) exitPhase() runnerPhase {
	if r.phase == runnerRunning && closed(r.done) {
		return runnerExited
	}
	return r.phase
}

// closed reports whether done has closed. A nil done never closes.
func closed(done <-chan struct{}) bool {
	select {
	case <-done:
		return true
	default:
		return false
	}
}
