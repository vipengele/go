package host

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"go.vipengele.org/commons/clock"
	"go.vipengele.org/commons/execctx"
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

	secondary   bool
	serviceName string
	initialiser func(context.Context) error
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
	if s.secondary && s.initialiser != nil {
		return settings{}, errors.New("host: a secondary host starts no root and takes no initialiser")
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
//
// A default Host makes its logger slog's default, unless the logger writes through that default, as
// logging.Default(), the loggers derived from it and a logger wrapping slog's initial handler do
// (see logging.Logger.FollowsDefault). Such a logger is not installed, so direct slog calls do not
// pass through its Redaction.
//
// With a logger of logging.New with no downstream handler as slog's default, log.Print calls go
// through it too. With one of logging.Wrap, or one with a downstream handler, only slog calls do:
// log.Print calls keep the output and flags they had, and each line is redacted by the rules of the
// logger on its way there (see logging.Logger.RedactingWriter).
//
// With a logger that has a handler writing through the log package, as slog's initial handler or one
// built over it does, no other goroutine may log through log or slog while Run sets up the process,
// or both can deadlock. Start such goroutines from a member or a Configure step, which run after the
// setup.
//
// Whether the logger has a downstream handler is read once, when Run sets up the process, so a
// handler added later must not write through the log package (see logging.Logger.AddDownstream).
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

// Secondary makes the Host leave alone what the process has one of: it sets no slog default and
// starts no root Execution context. Its logger and configuration are its own, and its members run
// under the root when one is started. It is for a Host beside a default one and for one in a test.
func Secondary() Option {
	return func(s *settings) error {
		s.secondary = true
		return nil
	}
}

// WithServiceName sets the service name members read with execctx.ServiceName, but those of a Group
// whose own name is a valid one. A default Host gives it to the root too. Without it members have the
// service name of the root, or that of the context Run is given when no root is started. A name that
// is not execctx.ValidServiceName is rejected.
func WithServiceName(name string) Option {
	return func(s *settings) error {
		if !execctx.ValidServiceName(name) {
			return fmt.Errorf("host: invalid service name %q", name)
		}
		s.serviceName = name
		return nil
	}
}

// WithInitialiser sets the function a default Host has execctx.Start call, to set the properties of
// the root. It runs once the Host's logger is slog's default, and its error is returned by Run with
// nothing started. A nil function is rejected, and so is any for a Secondary Host.
func WithInitialiser(initialise func(context.Context) error) Option {
	return func(s *settings) error {
		if initialise == nil {
			return errors.New("host: nil initialiser")
		}
		s.initialiser = initialise
		return nil
	}
}
