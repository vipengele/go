package selfupdate

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"go.vipengele.org/commons/clock"
	"go.vipengele.org/commons/logging"
)

// defaultMaxBootAttempts is the number of boots the updated build gets while the update is
// pending: the boot after the last of them rolls back.
const defaultMaxBootAttempts = 3

// Option configures a Machine in New. An Option that rejects its argument returns an error, which
// New reports.
type Option func(*Machine) error

// WithClock sets the clock behind the times a Machine records, StartedAt and UpdatedAt, and against
// which a Service judges the wait after a rollback. The default is clock.System(). A nil clock is
// rejected by New.
func WithClock(clk clock.Clock) Option {
	return func(m *Machine) error {
		if clk == nil {
			return errors.New("selfupdate: nil clock")
		}

		m.clock = clk

		return nil
	}
}

// WithMaxBootAttempts sets how many boots the updated build gets while its update is pending. Boot
// counts each one, and the boot that takes the count past n rolls back: with the default of 3, the
// fourth boot of an unconfirmed update restores the backup. An n below 1 is rejected by New.
func WithMaxBootAttempts(n int) Option {
	return func(m *Machine) error {
		if n < 1 {
			return fmt.Errorf("selfupdate: max boot attempts must be at least 1, got %d", n)
		}

		m.maxBootAttempts = n

		return nil
	}
}

// WithLogger sets the logger Apply reports through: a post-update hook that failed and a process
// no service supervisor restarts. Without it Apply's records go to logging.Default(), which writes
// through slog.Default() as it is when each record is written. A nil logger is rejected by New.
func WithLogger(logger *logging.Logger) Option {
	return func(m *Machine) error {
		if logger == nil {
			return errors.New("selfupdate: nil logger")
		}

		m.logger = logger

		return nil
	}
}

// WithSupervisorCheck sets what Apply's check for a service supervisor reads: label is the name the
// service is installed under, matched against launchd's XPC_SERVICE_NAME, and lookup reads the
// environment as os.LookupEnv does. The check is daemon.UnderSupervisor with the process's own pid;
// when it fails, Apply logs that nothing restarts the process into the installed binary. Without
// this option the label is empty, so launchd never matches, and lookup is os.LookupEnv. A nil
// lookup is rejected by New.
func WithSupervisorCheck(label string, lookup func(string) (string, bool)) Option {
	return func(m *Machine) error {
		if lookup == nil {
			return errors.New("selfupdate: nil environment lookup")
		}

		m.label = label
		m.lookupEnv = lookup

		return nil
	}
}

// defaultCycleTimeout bounds one update check of a Service when WithCycleTimeout is not given.
const defaultCycleTimeout = 10 * time.Minute

// defaultName is the Name of a Service when WithName is not given.
const defaultName = "selfupdate"

// ServiceOption configures a Service in NewService. A ServiceOption that rejects its argument returns
// an error, which NewService reports.
//
// The Service's clock is set with WithServiceClock and its logger with WithServiceLogger: WithClock and
// WithLogger set a Machine's.
type ServiceOption func(*scheduler) error

// WithServiceLogger sets the logger the Service reports its schedule and its failed checks through.
// Without it the records go to logging.Default(), which writes through slog.Default() as it is when
// each record is written. A nil logger is rejected.
func WithServiceLogger(logger *logging.Logger) ServiceOption {
	return func(s *scheduler) error {
		if logger == nil {
			return errors.New("selfupdate: nil logger")
		}

		s.logger = logger

		return nil
	}
}

// WithServiceClock sets the clock the Service waits on, for the first check, the interval between
// checks and the timeout of each. The default is clock.System(). A nil clock is rejected.
func WithServiceClock(clk clock.Clock) ServiceOption {
	return func(s *scheduler) error {
		if clk == nil {
			return errors.New("selfupdate: nil clock")
		}

		s.clock = clk

		return nil
	}
}

// WithName sets the Service's Name, which the Host reports it under. The default is
// "selfupdate". A blank name is rejected.
func WithName(name string) ServiceOption {
	return func(s *scheduler) error {
		if strings.TrimSpace(name) == "" {
			return errors.New("selfupdate: blank service name")
		}

		s.name = name

		return nil
	}
}

// WithCycleTimeout bounds one update check: its context ends once d has elapsed on the Service's
// clock. The default is 10 minutes. A d of zero or less is rejected.
func WithCycleTimeout(d time.Duration) ServiceOption {
	return func(s *scheduler) error {
		if d <= 0 {
			return fmt.Errorf("selfupdate: cycle timeout must be positive, got %v", d)
		}

		s.cycleTimeout = d

		return nil
	}
}
