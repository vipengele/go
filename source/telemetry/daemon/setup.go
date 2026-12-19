package daemon

import (
	"context"

	"go.vipengele.org/commons/logging"
	"go.vipengele.org/daemon"
	telemetry "go.vipengele.org/telemetry/core"
)

// Option configures Setup.
type Option func(*options)

// options is what the Options given to Setup set.
type options struct {
	errorHandler func(error)
	telemetry    []telemetry.Option
}

// WithErrorHandler sets the sink of every telemetry problem that must not stop the daemon: the
// export errors of the core (telemetry.WithErrorHandler), a process metric that fails to register
// when the Runner starts, and the error of the shutdown the Runner's Stop runs. Without it they are
// discarded. handler is called from several goroutines and must be safe for concurrent use. It must
// not write to the logger given to Setup, nor to any logger whose records reach the exporter: a
// failing export would then produce a record that fails to export in turn. A nil handler keeps the
// default.
func WithErrorHandler(handler func(error)) Option {
	return func(o *options) {
		if handler != nil {
			o.errorHandler = handler
		}
	}
}

// WithTelemetryOptions passes opts to telemetry.New, such as telemetry.WithHeaders for the
// credentials a collector requires or telemetry.WithWriter for the stdout exporter. A
// telemetry.WithErrorHandler among them is overridden by WithErrorHandler when that is given.
func WithTelemetryOptions(opts ...telemetry.Option) Option {
	return func(o *options) {
		o.telemetry = append(o.telemetry, opts...)
	}
}

// Result is what Setup builds: the Telemetry, and the Runners and Supervisor Options a tool adds to
// its daemon. A tool appends Runners and Options whether or not telemetry is enabled; both are empty
// when it is not.
type Result struct {
	telemetry *telemetry.Telemetry
	runners   []daemon.Runner
	options   []daemon.Option
}

// Telemetry returns the Telemetry Setup built, a disabled one when the Settings are disabled, for
// the other adapters of the tool.
func (r *Result) Telemetry() *telemetry.Telemetry { return r.telemetry }

// Runners returns the Runner that keeps the telemetry for the daemon's lifetime, or nothing when the
// Settings are disabled. Its Order is math.MinInt, so the Supervisor starts it first and stops it
// last only when it is listed ahead of every other Runner with that Order: a Runner with Order
// math.MinInt listed before it starts before it and stops after it, and the records of its shutdown
// are lost. A tool lists Runners first.
func (r *Result) Runners() []daemon.Runner { return r.runners }

// Options returns daemon.WithObserver of the observer that turns the Supervisor's events into spans,
// or nothing when the Settings are disabled.
func (r *Result) Options() []daemon.Option { return r.options }

// Setup builds the telemetry of a daemon from settings. Only an invalid configuration fails it, with
// the error of Settings.Validate, which it reports whether or not settings are enabled; a collector
// that is down fails neither Setup nor the daemon. ctx bounds building the exporters.
//
// Disabled settings build no SDK, and the Result holds no Runner and no Option. Enabled settings
// build the Telemetry, make it the OpenTelemetry global with SetGlobal (a daemon is one per
// process), and add its log bridge (telemetry.NewLogHandler) as a downstream handler of logger, the
// Redacting logger of the tool; a nil logger exports no log record. The exporter receives exactly
// what logger writes locally, redacted by logger's Redaction and nothing more: error text the
// Supervisor logs under "err" is exported as written, and a credential the Redaction does not match,
// one in a URL query for instance, reaches the collector, so a tool that exports logs adds a rule
// for it (Redaction.Keys, Redaction.Pattern).
//
// Only records that reach logger's handler from then on are exported, whoever writes them: a record
// written before Setup is not, and a record of a library given no logger, written through
// logging.Default, is when slog.Default writes through logger.Handler(), as it does under the cli
// core's WithLogging. A tool that wants those records kept off the collector passes Setup a
// separately built Logger that is not the slog default.
//
// The Result's Runner starts the runtime and host process metrics and shuts the Telemetry down in
// the stop phase, and its Option installs the observer. The tool shuts the Telemetry down with
// Result.Telemetry().Shutdown, under a bounded context, once Setup succeeds, whether or not
// daemon.New or Run follow: a daemon.New error, and a Run that ends before it starts any Runner
// (instance lock not acquired, update guard rollback or Boot error), have no stop phase. Shutdown is
// idempotent, so that call is safe after the Runner's own.
func Setup(ctx context.Context, settings Settings, logger *logging.Logger, opts ...Option) (*Result, error) {
	if err := settings.Validate(); err != nil {
		return nil, err
	}

	var o options
	for _, opt := range opts {
		opt(&o)
	}

	topts := o.telemetry
	if o.errorHandler != nil {
		topts = append(topts[:len(topts):len(topts)], telemetry.WithErrorHandler(o.errorHandler))
	}

	t, err := telemetry.New(ctx, settings.Config(), topts...)
	if err != nil {
		return nil, err
	}

	if !t.Enabled() {
		return &Result{telemetry: t}, nil
	}

	t.SetGlobal()
	if logger != nil {
		logger.AddDownstream(telemetry.NewLogHandler(t))
	}

	return &Result{
		telemetry: t,
		runners:   []daemon.Runner{newRunner(t, o.errorHandler)},
		options:   []daemon.Option{daemon.WithObserver(newObserver(t.TracerProvider().Tracer(scopeName)))},
	}, nil
}

// scopeName is the instrumentation scope of the spans the observer emits.
const scopeName = "go.vipengele.org/telemetry/daemon"
