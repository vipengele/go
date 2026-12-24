package host

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"go.vipengele.org/commons/clock"
	"go.vipengele.org/commons/logging"
)

// defaultGrace is the grace period when WithGrace is not given.
const defaultGrace = 10 * time.Second

// defaultStartTimeout is the start timeout when WithStartTimeout is not given.
const defaultStartTimeout = 30 * time.Second

// PanicPolicy decides what a running member that exits with a *PanicError means for the others. It
// does not apply to a panic in Start, which is always a start failure, nor to a panic during the
// stop phase, which is always a stop problem. The zero value is PanicFail.
type PanicPolicy int

const (
	// PanicFail counts a panic exit as that member's failure, which stops the others.
	PanicFail PanicPolicy = iota

	// PanicIsolate records the panic while the other members keep running. The member counts as
	// stopped, and its *PanicError is reported at the end.
	PanicIsolate
)

// settings is what the Options set. It does not change once New returns.
type settings struct {
	grace        time.Duration
	startTimeout time.Duration
	policy       PanicPolicy
	clock        clock.Clock
	observers    []Observer
	signals      <-chan os.Signal
	logger       *logging.Logger
	args         []string
	lookupEnv    func(string) (string, bool)
}

// Option configures how members are run. An Option that rejects its argument returns an error.
type Option func(*settings) error

// newSettings returns the defaults with opts applied.
func newSettings(opts ...Option) (settings, error) {
	s := settings{
		grace:        defaultGrace,
		startTimeout: defaultStartTimeout,
		clock:        clock.System(),
		logger:       logging.Default(),
		lookupEnv:    os.LookupEnv,
	}
	if len(os.Args) > 0 {
		s.args = os.Args[1:]
	}
	for _, opt := range opts {
		if opt == nil {
			return settings{}, errors.New("host: nil option")
		}
		if err := opt(&s); err != nil {
			return settings{}, err
		}
	}
	return s, nil
}

// WithGrace sets the grace period: how long all the members together have to stop. The default is
// ten seconds. A grace that is zero or negative is rejected.
func WithGrace(grace time.Duration) Option {
	return func(s *settings) error {
		if grace <= 0 {
			return fmt.Errorf("host: grace period must be positive, got %v", grace)
		}
		s.grace = grace
		return nil
	}
}

// WithStartTimeout sets the start timeout: how long the start phase, every member's Start in turn,
// may take. The default is thirty seconds. A timeout that is zero or negative is rejected.
func WithStartTimeout(timeout time.Duration) Option {
	return func(s *settings) error {
		if timeout <= 0 {
			return fmt.Errorf("host: start timeout must be positive, got %v", timeout)
		}
		s.startTimeout = timeout
		return nil
	}
}

// WithPanicPolicy sets the PanicPolicy of every member, those of Groups included. The default is
// PanicFail. A policy that is not one of the defined ones is rejected.
func WithPanicPolicy(policy PanicPolicy) Option {
	return func(s *settings) error {
		if policy != PanicFail && policy != PanicIsolate {
			return fmt.Errorf("host: unknown panic policy %d", policy)
		}
		s.policy = policy
		return nil
	}
}

// WithObserver adds an Observer, which receives every Event. Given more than once, each Observer
// receives them, in the order given. A nil Observer is rejected.
func WithObserver(o Observer) Option {
	return func(s *settings) error {
		if o == nil {
			return errors.New("host: nil observer")
		}
		s.observers = append(s.observers, o)
		return nil
	}
}

// WithClock sets the clock the start timeout and the grace period are measured against. The
// default is clock.System(). A nil clock is rejected.
func WithClock(clk clock.Clock) Option {
	return func(s *settings) error {
		if clk == nil {
			return errors.New("host: nil clock")
		}
		s.clock = clk
		return nil
	}
}

// WithSignalSource has UseSignals take each value of source as a signal, instead of registering for
// those of the process, as a test does to send its own. A closed source reads as signals without
// end. A nil source is rejected.
func WithSignalSource(source <-chan os.Signal) Option {
	return func(s *settings) error {
		if source == nil {
			return errors.New("host: nil signal source")
		}
		s.signals = source
		return nil
	}
}

// WithLogger sets the logger of the Host until the logging step returns one, and for good without a
// logging step. The default is logging.Default(). A nil logger is rejected.
func WithLogger(l *logging.Logger) Option {
	return func(s *settings) error {
		if l == nil {
			return errors.New("host: nil logger")
		}
		s.logger = l
		return nil
	}
}

// WithArgs sets what Args returns, the arguments without the program name, in place of those of the
// process. None at all is a program run without arguments.
func WithArgs(args []string) Option {
	return func(s *settings) error {
		s.args = slices.Clone(args)
		return nil
	}
}

// WithLookupEnv sets the function LookupEnv reads the environment through, in place of
// os.LookupEnv. A nil function is rejected.
func WithLookupEnv(lookup func(string) (string, bool)) Option {
	return func(s *settings) error {
		if lookup == nil {
			return errors.New("host: nil environment lookup")
		}
		s.lookupEnv = lookup
		return nil
	}
}
