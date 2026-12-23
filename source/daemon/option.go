package daemon

import (
	"errors"
	"fmt"
	"time"

	"go.vipengele.org/cli/spec"
	"go.vipengele.org/cli/spec/paths"
	"go.vipengele.org/commons/clock"
	"go.vipengele.org/commons/execctx"
	"go.vipengele.org/commons/logging"
	"go.vipengele.org/httpserver/health"
)

// PanicPolicy decides what a running Runner that exits with a *PanicError means for the other
// Runners. It does not apply to a panic in Start, which is always a start failure, nor to a panic
// during shutdown, which is always a stop problem. The zero value is PanicFail.
type PanicPolicy int

const (
	// PanicFail counts a panic exit as that Runner's failure, which shuts the rest of the Runners
	// down.
	PanicFail PanicPolicy = iota

	// PanicIsolate records the Runner as failed while its siblings keep running. The *PanicError
	// joins into the result of Run.
	PanicIsolate
)

// valid reports whether p is one of the defined policies.
func (p PanicPolicy) valid() bool {
	return p == PanicFail || p == PanicIsolate
}

// Option configures a Supervisor in New. An Option that rejects its argument returns an error,
// which New reports.
type Option func(*Supervisor) error

// WithGrace sets the grace period: how long the Runners have to stop once shutdown begins. The
// default is ten seconds. A grace that is zero or negative is rejected by New.
func WithGrace(grace time.Duration) Option {
	return func(s *Supervisor) error {
		if grace <= 0 {
			return fmt.Errorf("daemon: grace period must be positive, got %v", grace)
		}
		s.grace = grace
		return nil
	}
}

// WithServiceName sets the service name of the execution context the Runners run under, which every
// Runner's Start context reads with execctx.ServiceName. Without it they have the service name of
// the static root, or that of the context Run is given when no root is started. A name that is not
// execctx.ValidServiceName is rejected by New.
func WithServiceName(name string) Option {
	return func(s *Supervisor) error {
		if !execctx.ValidServiceName(name) {
			return fmt.Errorf("daemon: invalid service name %q", name)
		}
		s.serviceName = name
		return nil
	}
}

// WithStartTimeout sets the start timeout: how long the whole start phase, every Runner's Start
// in turn, may take. The default is thirty seconds. A timeout that is zero or negative is rejected
// by New.
func WithStartTimeout(timeout time.Duration) Option {
	return func(s *Supervisor) error {
		if timeout <= 0 {
			return fmt.Errorf("daemon: start timeout must be positive, got %v", timeout)
		}
		s.startTimeout = timeout
		return nil
	}
}

// WithClock sets the clock the Supervisor measures its deadlines against: the start timeout, the
// grace period and the deadline of a reload round. The default is clock.System(). A nil clock is
// rejected by New.
func WithClock(clk clock.Clock) Option {
	return func(s *Supervisor) error {
		if clk == nil {
			return errors.New("daemon: nil clock")
		}
		s.clock = clk
		return nil
	}
}

// WithReady registers ready, which Run calls once, after every Runner's Start has returned, at the
// moment the Supervisor begins waiting for shutdown. It is not called again while Run waits, after
// a reload round or a panic exit isolated under PanicIsolate, and it is never called when the start
// phase fails or ends early. Run calls it synchronously on its own goroutine, so a ready that
// blocks blocks Run: until it returns, the Supervisor does not notice a Runner exiting or the
// cancellation of Run's context. A ready with work to do starts its own goroutine. A nil ready is
// rejected by New.
func WithReady(ready func()) Option {
	return func(s *Supervisor) error {
		if ready == nil {
			return errors.New("daemon: nil ready")
		}
		s.ready = ready
		return nil
	}
}

// WithSystemd has Run tell systemd how the run goes, through the notification protocol of the
// systemd package, with lookup reading the environment the service manager set, as
// spec.Env.LookupEnv does. The process environment is never read nor changed. A nil lookup is
// rejected by New.
//
// Run sends READY=1 once, at the point WithReady's callback is called, after it returns: after
// every Runner's Start has returned, synchronously on Run's goroutine. It sends STOPPING=1 when
// the stop phase begins, also after a failed start phase, which sends no READY=1. A Run that
// cannot take the instance lock of WithInstanceLock sends neither, nor does one whose update guard
// of WithUpdateGuard fails its Boot or reports a rollback.
//
// When WATCHDOG_USEC is set, and WATCHDOG_PID, if set, names this process, Run arms a watchdog
// after READY=1: at once and then every half of WATCHDOG_USEC, on the clock of WithClock, it sends
// WATCHDOG=1. With WithHealth it first runs the Liveness checks of the Health, each under the
// Health's check timeout, and sends WATCHDOG=1 only when every one passes, so systemd restarts a
// process that is not live; a check that hangs holds the ping back for as long as it runs. Half of
// WATCHDOG_USEC is the target the ticks are scheduled for, not a deadline: a tick, the Liveness
// snapshot plus the WATCHDOG=1 write, runs past it when the checks are slow, and the next tick
// then starts as soon as it finishes, so its ping is late against that schedule by the overrun.
// The write alone is bounded at the one second systemd.Notify puts on it. systemd restarts the
// process only when the time since the preceding accepted ping exceeds the whole of
// WATCHDOG_USEC. Without WithHealth the ping is unconditional. The watchdog is disarmed
// as the stop phase begins, before STOPPING=1, and no WATCHDOG=1 is sent after that, even by a
// tick whose checks were still running; a ping already being sent when the stop phase begins can
// delay it by up to the one-second bound systemd.Notify puts on a write. A WATCHDOG_USEC or
// WATCHDOG_PID that cannot be parsed is logged as a warning and leaves the watchdog off.
//
// Outside systemd, when NOTIFY_SOCKET is absent or empty, and on any operating system but Linux,
// nothing is sent and nothing is logged. A notification that fails to send is logged as a warning
// through the Supervisor's logger and never fails Run. WithSystemd keeps its own state: it does not
// replace the callback of WithReady, and both run.
func WithSystemd(lookup func(key string) (string, bool)) Option {
	return func(s *Supervisor) error {
		if lookup == nil {
			return errors.New("daemon: nil systemd lookup")
		}
		s.systemd = lookup
		return nil
	}
}

// WithWindowsService has Run serve the run as a Windows service when the process runs under the
// Windows service control manager (SCM). Off Windows, and on Windows when the SCM did not start the
// process, it does nothing and Run behaves as without it. An error finding out whether the SCM
// started the process is returned by Run, which then starts no Runner.
//
// Under the SCM, Run hands the whole run to the SCM, the instance lock of WithInstanceLock
// included, and reports its progress: start-pending, accepting no control, with a wait hint of the
// start timeout of WithStartTimeout, until the point WithReady's callback is called, then running,
// accepting Stop and Shutdown. A Stop or Shutdown reports stop-pending, with a wait hint of the
// grace period of WithGrace plus a margin, and cancels the context the run uses, which carries the
// values and the cancellation of ctx. Interrogate is answered with the current status.
//
// The service is registered with the dispatcher under no name, which the SCM ignores for a service
// that runs in its own process. A program must reach Run promptly: the SCM fails a service that
// does not connect to its dispatcher within its start timeout, about 30 seconds by default, so
// nothing slow belongs between the start of main and Run.
//
// When the run ends the service stops with a service-specific exit code (ADR-0034, "On Windows a
// requested restart is a non-zero service exit"): 0 when the SCM asked for the stop, whatever the
// run returned; WindowsRestartExitCode for an error RestartRequested reports; and
// WindowsFailureExitCode for every other ending, a failed start and a nil error after ctx ended
// included. A service installed by go.vipengele.org/daemon/service is relaunched by the SCM on any
// non-zero code and stays stopped on 0. A second Run returns ErrAlreadyRan before it asks whether
// the SCM started the process, so it never reaches the SCM: a process starts the SCM's dispatcher
// once.
//
// Run returns once the SCM has recorded the stop, with what the run returned, so the caller's
// handling of that error is the same as outside the SCM; the exit status of the process does not
// reach the SCM, which has already recorded the exit code. Should the SCM's dispatcher fail, its
// error is returned, joined after the run's error when the run took place.
func WithWindowsService() Option {
	return func(s *Supervisor) error {
		s.windowsService = true
		return nil
	}
}

// WithHealth has New register the Supervisor's health checks in h: supervisor.live, a Liveness
// check, supervisor.ready, a Readiness check, and a Readiness check named after each Runner that
// is a HealthChecker. New registers them as its last step, all or none, so a New that fails leaves
// h as it was. A nil h is rejected by New.
func WithHealth(h *health.Health) Option {
	return func(s *Supervisor) error {
		if h == nil {
			return errors.New("daemon: nil health")
		}
		s.health = h
		return nil
	}
}

// WithPanicPolicy sets what a panic exit of a running Runner means for its siblings. The default is PanicFail.
// A value that is not a defined PanicPolicy is rejected by New.
func WithPanicPolicy(policy PanicPolicy) Option {
	return func(s *Supervisor) error {
		if !policy.valid() {
			return fmt.Errorf("daemon: unknown panic policy %d", int(policy))
		}
		s.policy = policy
		return nil
	}
}

// WithInstanceLock makes Run hold the instance lock of the tool id, as AcquireInstance takes it
// with opts, for as long as any Runner may be running. Run takes the lock before the first Start
// and releases it once every Runner has been stopped; while another instance holds it, Run starts
// no Runner and returns the *AlreadyRunningError. An identity that fails its Validate is rejected
// by New.
func WithInstanceLock(id spec.Identity, opts paths.Options) Option {
	return func(s *Supervisor) error {
		if err := id.Validate(); err != nil {
			return fmt.Errorf("daemon: instance lock: %w", err)
		}
		s.instance = &instanceLock{id: id, opts: opts}
		return nil
	}
}

// WithUpdateGuard has Run guard a self-update of the binary with g, typically a
// *selfupdate.Machine of go.vipengele.org/daemon/selfupdate. A nil g is rejected by New.
//
// Run calls g.Boot with its context once the instance lock of WithInstanceLock, if any, is held,
// before the first Start, under the Windows service control manager too. A Boot that returns an
// error and no rollback fails closed: Run returns the error, wrapped as "daemon: update guard
// boot:", and starts no Runner. A Boot that reports a rollback makes Run return, with no Runner
// started, an error wrapping ErrRestartRequired alone, so RestartRequested is true and the process
// exits for the restored binary to be started; under WithWindowsService that is a stop with
// WindowsRestartExitCode. An error Boot returns beside a rollback, the restored binary's record not
// stored, is logged at Warn as "update rollback not recorded" and left out of what Run returns.
//
// Run calls g.Confirm with its context once, after the callback of WithReady, READY=1 of
// WithSystemd and the running status of WithWindowsService, so neither waits for it. It is called
// synchronously on Run's goroutine: until it returns, the Supervisor does not notice a Runner
// exiting or the cancellation of Run's context. A Confirm error is logged at Error as "update
// confirm failed" and the run goes on. Confirm is never called when the start phase fails or ends
// early.
func WithUpdateGuard(g UpdateGuard) Option {
	return func(s *Supervisor) error {
		if g == nil {
			return errors.New("daemon: nil update guard")
		}
		s.updateGuard = g
		return nil
	}
}

// WithObserver adds o to the Observers of the Supervisor, after any added before it. Run gives
// every Observer, in turn, the Events of each Runner's start, stop and failure, of each reload
// round of WithReload and of the Boot and Confirm of WithUpdateGuard; see Observer for how it is
// called and with which context. Observe is synchronous, so one that blocks delays Run whatever its
// context, and its time counts against the deadline of the phase that gives the event, so a later
// check of that deadline can make Run return ErrStartTimeout, ErrReloadTimeout or ErrStopTimeout; a
// panicking one never changes what Run returns. A nil o is rejected by New.
func WithObserver(o Observer) Option {
	return func(s *Supervisor) error {
		if o == nil {
			return errors.New("daemon: nil observer")
		}
		s.observers = append(s.observers, o)
		return nil
	}
}

// WithLogger sets the logger the Supervisor reports through. Without it Run's records go to
// logging.Default(), which writes through slog.Default() as it is when each record is written, so a
// default installed at any time takes the records that follow. A nil logger is rejected by New.
func WithLogger(logger *logging.Logger) Option {
	return func(s *Supervisor) error {
		if logger == nil {
			return fmt.Errorf("daemon: logger must not be nil")
		}
		s.logger = logger
		return nil
	}
}
