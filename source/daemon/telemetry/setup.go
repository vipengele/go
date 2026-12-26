package telemetry

import (
	"context"

	"go.vipengele.org/commons/logging"
	"go.vipengele.org/commons/redaction"
	"go.vipengele.org/daemon"
	telemetry "go.vipengele.org/telemetry/core"
)

// Option configures Setup.
type Option func(*options)

// options is what the Options given to Setup set.
type options struct {
	errorHandler func(error)
	telemetry    []telemetry.Option
	redactor     *redaction.Redactor
}

// WithErrorHandler sets the sink of every telemetry problem that must not stop the daemon: the
// export errors of the core (telemetry.WithErrorHandler), a process metric that fails to register
// when the Runner starts, and the error of the shutdown the Runner's Stop runs. Without it they are
// discarded. handler is called from several goroutines and must be safe for concurrent use. It must
// not write to the logger given to Setup, nor to any logger whose records reach the exporter: a
// failing export would then produce a record that fails to export in turn. The Runner's Stop calls
// it with the shutdown's error before it returns, within the Supervisor's grace period, so a handler
// that blocks longer than the margin Stop keeps (a tenth of the time left, at most 250ms) makes Run
// return ErrStopTimeout; it returns promptly. A nil handler keeps the default.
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

// WithRedaction gives the observer red, the Redaction the tool builds its logger with, so spans and
// log records are redacted by one rule: the Error status description of a span is then the text of
// its error redacted by red. Without it a span carries the error's type and no error text. red
// redacts text as the logger does, so a credential it does not match reaches the collector, and a
// tool adds a Redaction.Pattern rule for it: Redaction.Keys matches an attribute key, "Name:" in
// text and a JSON key, never a name=value query parameter inside a string. The span's error is the
// one the Supervisor gives its observers, with a URL's query values left in, which the Supervisor
// strips only from the log record, so a URL query token needs that rule to stay out of the spans. The
// zero Redaction redacts nothing, so passing it exports the error text as written. The span of a
// rejected reload carries no error text whatever red is, since that text may quote a configuration
// value no rule recognises.
func WithRedaction(red redaction.Redaction) Option {
	return func(o *options) {
		o.redactor = redaction.New(red)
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
// Redacting logger of the tool. A nil logger attaches no bridge, so no slog record is exported, but
// the global logger provider still exports what an OpenTelemetry log emitter writes to it;
// Settings.Logs false disables all log export.
//
// The exporter receives every record logger's redacting handler emits, redacted by logger's
// Redaction and nothing more. The bridge decides its own level, so a record below the level of
// logger's local output (a Debug record under an Info writer) is exported though never written. What
// only the RedactingWriter beneath a Logger built by logging.New redacts in the written line, such
// as the whole object of a group opened by WithGroup under a sensitive key name (Authorization) in
// a JSON line, is exported unredacted: a tool logs a secret as an attribute whose key the Redaction
// names, never as the child of a group so named. Error text the Supervisor logs under "err" has the
// query values, fragment and userinfo password of every *url.Error in it stripped; any other
// credential in it the Redaction does not match reaches the collector, so a tool that exports logs
// adds a Redaction.Pattern rule for it: Redaction.Keys matches an attribute key, "Name:" in text and
// a JSON key, never a name=value parameter inside a string.
//
// Only records that reach logger's handler from then on are exported, whoever writes them: a record
// written before Setup is not, and a record of a library given no logger, written through
// logging.Default, is when slog.Default writes through logger.Handler(), as it does under the cli
// core's WithLogging. A tool that wants those records kept off the collector passes Setup a
// separately built Logger that is not the slog default.
//
// The Result's Runner starts the runtime and host process metrics and shuts the Telemetry down in
// the stop phase, and its Option installs the observer, whose spans carry error text only when
// WithRedaction gives it the Redaction to redact it by; a tool passes the Redaction it builds logger
// with. That Redaction is all a span's error text is redacted by, so a URL's query token, which the
// Supervisor strips from the log record alone, needs a Redaction.Pattern rule to stay out of the
// spans, as WithRedaction describes. The span of a rejected reload never carries error
// text. The tool shuts the Telemetry down with
// Result.Telemetry().Shutdown, under a bounded context, once Setup succeeds, whether or not
// daemon.New or Run follow: a daemon.New error, and a Run that ends before it starts any Runner
// (instance lock not acquired, update guard rollback or Boot error), have no stop phase. Shutdown is
// idempotent, so that call is safe after the Runner's own. After a grace period that ran out, that
// call can itself start the shutdown and hold the process up to its timeout past Run, since the
// Runner's Stop may not have begun: a tool fits the grace period and this timeout within its service
// manager's stop window. When the grace period has run out, the Runner's Stop can still start the
// shutdown, which then gives each signal only the core's floor; a later Shutdown waits for it and
// cannot extend it, so its timeout bounds only how long the process waits. A tool whose final flush
// needs more time sizes the grace period so it does not run out.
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
		options:   []daemon.Option{daemon.WithObserver(newObserver(t.TracerProvider().Tracer(scopeName), o.redactor))},
	}, nil
}

// scopeName is the instrumentation scope of the spans the observer emits.
const scopeName = "go.vipengele.org/daemon/telemetry"
