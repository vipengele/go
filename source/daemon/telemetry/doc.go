// Package telemetry adapts a vipengele daemon to telemetry.
//
// Settings is the telemetry section a daemon's own configuration holds, the keys of the core
// telemetry.Config. Setup builds the Telemetry from Settings and returns the Runners and Supervisor
// Options a tool appends to its daemon, both empty when telemetry is disabled. With this package
// imported beside go.vipengele.org/daemon:
//
//	red := redaction.NewRedaction().HTTP().
//		Pattern("query-token", regexp.MustCompile(`access_token=[^&\s"]+`), nil)
//	logger, err := logging.New(logging.Options{Writer: os.Stderr, Redaction: red})
//	if err != nil {
//		return err
//	}
//
//	// The same Redaction redacts the error text of the spans and the log records; the query-token
//	// rule covers a URL query in span text, which the Supervisor strips only from its log records.
//	tel, err := telemetry.Setup(ctx, cfg.Telemetry, logger,
//		telemetry.WithRedaction(red),
//		telemetry.WithErrorHandler(onTelemetryError))
//	if err != nil {
//		return err
//	}
//
//	// The Runner flushes in the stop phase and Shutdown is idempotent, so this is safe after it. A
//	// Run that ends before it starts a Runner (the instance lock is held, the update guard rolls the
//	// update back, Boot fails) and a daemon.New error have no stop phase to flush in. After a grace
//	// period that ran out it can itself start the shutdown and hold the process up to its timeout
//	// past Run: fit the grace period and this timeout within the service manager's stop window. When
//	// the Runner's Stop starts the shutdown after the grace period ran out, each signal gets only
//	// the core's floor and this call waits for it without extending it: size the grace period so
//	// it does not run out if the final flush needs more time.
//	defer func() {
//		flushCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
//		defer cancel()
//		_ = tel.Telemetry().Shutdown(flushCtx)
//	}()
//
//	sup, err := daemon.New(append(tel.Runners(), runners...), append(tel.Options(), opts...)...)
//	if err != nil {
//		return err
//	}
//	runErr := sup.Run(ctx)
//
// When telemetry is enabled, Setup makes the Telemetry the OpenTelemetry global and adds the log
// bridge to the tool's Redacting logger; a nil logger attaches no bridge, so no slog record is
// exported, but the global logger provider still exports what an OpenTelemetry log emitter writes to
// it, and Settings.Logs false disables all log export. The exporter receives every record the
// logger's redacting handler emits, redacted by its Redaction and nothing more. The bridge decides
// its own level, so a record below the level of the logger's local output is exported though never
// written, and what only the RedactingWriter redacts in the written line, such as the object of a
// WithGroup group under a sensitive key name, is exported unredacted: a tool logs a secret as an
// attribute whose key the Redaction names, never as the child of such a group. Error text the
// Supervisor logs under "err" has the query values, fragment and userinfo password of every
// *url.Error in it stripped; any other credential in it the Redaction does not match reaches the
// collector, and a tool that exports logs adds a Redaction.Pattern rule for it, since Redaction.Keys
// never matches a name=value parameter inside a string. The spans carry the error text only when
// Setup is given WithRedaction, redacted by that Redaction and nothing more: the Supervisor gives its
// observers the error unstripped, so a URL query token reaches a span's description unless a Pattern
// rule of that Redaction matches it. Without WithRedaction the spans carry the error's type alone, as
// the span of a rejected reload always does: its error may quote a configuration value no rule
// recognises.
// Every record that reaches the logger's handler is exported, including those of libraries given no
// logger that write through logging.Default while slog.Default writes through that handler; a tool
// that wants them kept off the collector passes Setup a Logger that is not the slog default. The
// Runner it returns starts first and stops last when it is listed ahead of every other Runner with
// Order math.MinInt: it starts the runtime and host process metrics, and its Stop flushes every
// signal and shuts the Telemetry down, the spans of the other Runners' shutdown included, within
// what remains of the Supervisor's grace period. Shutdown is idempotent, so the tool's own call
// after Setup succeeds is safe and is what exports the signals of a Run that ended before any Runner
// started. The
// observer installed by the Options turns the Supervisor's runner, reload and update events into
// spans. A collector that is down never fails the daemon: its errors go to the WithErrorHandler sink.
package telemetry
