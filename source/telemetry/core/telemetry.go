package telemetry

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/log"
	lognoop "go.opentelemetry.io/otel/log/noop"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/propagation"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
)

// Telemetry holds the tracer, meter and logger providers New builds from a Config. A disabled
// Telemetry, and a nil one, holds no-op providers.
type Telemetry struct {
	enabled bool

	tracerProvider trace.TracerProvider
	meterProvider  metric.MeterProvider
	loggerProvider log.LoggerProvider

	errorHandler func(error)

	// exportErrors receives the errors of the exporter wrappers; nil in a disabled Telemetry.
	exportErrors *exportErrors

	// shutdowns runs in order: traces, then metrics, then logs.
	shutdowns []shutdownStep

	// httpClients holds the transports of the OTLP/HTTP exporters, whose idle connections the
	// shutdown closes after its steps; nil for every other exporter.
	httpClients *httpClients

	// shutdownOnce starts the shutdown, which sets shutdownErr and then closes shutdownDone.
	shutdownOnce sync.Once
	shutdownDone chan struct{}
	shutdownErr  error
}

// shutdownStep flushes and shuts down the provider of one signal.
type shutdownStep struct {
	signal string
	fn     func(context.Context) error
}

// WithErrorHandler sets the sink of export errors. The SDK exports in the background, so an export
// that fails, such as one to a collector that is down, never fails the caller: its error goes to
// handler, and is discarded when no handler is set. handler is called from the SDK's goroutines and
// must be safe for concurrent use. It must not write to a logger whose records reach this
// Telemetry's exporter: a failing export would then produce a log record that fails to export in
// turn. A nil handler keeps the default.
//
// An error handler receives or Shutdown returns is one line, every control character escaped, since
// its text carries the collector's response. A credential in that text is replaced by
// [REDACTED]: every non-empty header value given with WithHeaders or set by
// OTEL_EXPORTER_OTLP_HEADERS or a per-signal OTEL_EXPORTER_OTLP_*_HEADERS variable, and the part of
// such a value after its first space, the token of "Bearer <token>"; and, from the URL of
// OTEL_EXPORTER_OTLP_ENDPOINT or a per-signal OTEL_EXPORTER_OTLP_*_ENDPOINT variable, its user
// information, its query and a path other than "/", /v1/traces, /v1/metrics and /v1/logs. An error
// whose text redaction changed has no path to the exporter's error: errors.Unwrap returns
// context.DeadlineExceeded or context.Canceled when the export ended with one, and nil otherwise. An
// error redaction left unchanged wraps the exporter's error.
//
// Redaction covers only the errors handed to handler and returned by Shutdown. The SDK passes the
// error of an export it retries, the collector's response included, to OpenTelemetry's own
// diagnostic logger (otel.SetLogger) before the error reaches this package; a host that enables that logger's debug
// output receives that text unredacted.
func WithErrorHandler(handler func(error)) Option {
	return func(o *options) {
		if handler != nil {
			o.errorHandler = handler
		}
	}
}

// New builds the Telemetry cfg describes. A disabled cfg is not validated and returns a Telemetry of
// no-op providers, building no SDK and starting no goroutine. An enabled cfg is validated, then each
// signal it switches on gets an SDK provider over the configured exporter, and each signal it
// switches off a no-op provider. ExporterNone gives a switched-on signal an SDK provider that records
// and exports nothing. OTLP exporters connect lazily, so a collector that is down does not fail New.
//
// New sets no OpenTelemetry global; SetGlobal does. The caller calls Shutdown before the process
// exits.
func New(ctx context.Context, cfg Config, opts ...Option) (*Telemetry, error) {
	if !cfg.Enabled {
		return disabled(), nil
	}

	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	o := newOptions(opts)

	sink := &exportErrors{handler: o.errorHandler, redact: newRedactor(o.headers)}

	// NewSchemaless keeps the last value for a key, so the configured service name wins over
	// both WithResourceAttributes and the environment.
	attrs := append(o.resourceAttributes, semconv.ServiceName(cfg.ServiceName))
	res, err := resource.Merge(resource.Default(), resource.NewSchemaless(attrs...))
	if err != nil {
		return nil, fmt.Errorf("telemetry: resource: %w", err)
	}

	e, err := buildExporters(ctx, cfg, o, defaultConstructors())
	if err != nil {
		return nil, err
	}

	t := disabled()
	t.enabled = true
	t.errorHandler = o.errorHandler
	t.exportErrors = sink
	t.httpClients = e.httpClients

	// The SDK bounds an OTLP/HTTP export only per request when it is given a client, so the wrappers
	// bound the whole export, retries and their backoff included.
	var timeout time.Duration
	if cfg.Exporter == ExporterOTLPHTTP {
		timeout = otlpHTTPTimeout
	}

	if cfg.Traces {
		tpOpts := []sdktrace.TracerProviderOption{
			sdktrace.WithResource(res),
			sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.TraceIDRatioBased(cfg.SampleRatio))),
		}
		if e.span != nil {
			tpOpts = append(tpOpts, sdktrace.WithBatcher(spanExporter{e.span, sink, timeout, o.spanErrorText}))
		}

		tp := sdktrace.NewTracerProvider(tpOpts...)
		t.tracerProvider = tp
		t.shutdowns = append(t.shutdowns, shutdownStep{"traces", tp.Shutdown})
	}

	if cfg.Metrics {
		mpOpts := []sdkmetric.Option{sdkmetric.WithResource(res)}
		if e.metric != nil {
			mpOpts = append(mpOpts, sdkmetric.WithReader(sdkmetric.NewPeriodicReader(
				metricExporter{e.metric, sink, timeout}, sdkmetric.WithInterval(cfg.MetricsInterval))))
		}

		mp := sdkmetric.NewMeterProvider(mpOpts...)
		t.meterProvider = mp
		t.shutdowns = append(t.shutdowns, shutdownStep{"metrics", mp.Shutdown})
	}

	if cfg.Logs {
		lpOpts := []sdklog.LoggerProviderOption{sdklog.WithResource(res)}
		if e.log != nil {
			lpOpts = append(lpOpts, sdklog.WithProcessor(sdklog.NewBatchProcessor(logExporter{e.log, sink, timeout})))
		}

		lp := sdklog.NewLoggerProvider(lpOpts...)
		t.loggerProvider = lp
		t.shutdowns = append(t.shutdowns, shutdownStep{"logs", lp.Shutdown})
	}

	return t, nil
}

// disabled returns a Telemetry of no-op providers.
func disabled() *Telemetry {
	return &Telemetry{
		tracerProvider: tracenoop.NewTracerProvider(),
		meterProvider:  metricnoop.NewMeterProvider(),
		loggerProvider: lognoop.NewLoggerProvider(),
	}
}

// Enabled reports whether t was built from an enabled Config.
func (t *Telemetry) Enabled() bool {
	return t != nil && t.enabled
}

// TracerProvider returns the tracer provider, a no-op one when traces are off.
func (t *Telemetry) TracerProvider() trace.TracerProvider {
	if t == nil {
		return tracenoop.NewTracerProvider()
	}

	return t.tracerProvider
}

// MeterProvider returns the meter provider, a no-op one when metrics are off.
func (t *Telemetry) MeterProvider() metric.MeterProvider {
	if t == nil {
		return metricnoop.NewMeterProvider()
	}

	return t.meterProvider
}

// LoggerProvider returns the logger provider, a no-op one when logs are off.
func (t *Telemetry) LoggerProvider() log.LoggerProvider {
	if t == nil {
		return lognoop.NewLoggerProvider()
	}

	return t.loggerProvider
}

// Propagator returns the W3C trace context and baggage propagator that SetGlobal installs. It is
// valid on a nil or disabled Telemetry, whose spans carry no recording context to propagate.
func (t *Telemetry) Propagator() propagation.TextMapPropagator {
	return propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{})
}

// Shutdown flushes and shuts down the providers: traces, then metrics, then logs. It returns, joined,
// the error of each provider's step and the error of every export that fails between the start of
// the shutdown and the end of its last step, except an export whose context was cancelled, whose
// error reaches only the handler WithErrorHandler set. A step that runs out of its share ends
// with its deadline error joined to the result, and does not wait for the provider's exports to
// stop. An export still running when its step ends, the provider's final export or one it started
// earlier, may complete or fail after Shutdown has read the collected errors, and even after
// Shutdown has returned; its error then reaches only the handler, and the records of a failed
// export are lost. A nil result therefore means that no step ran out of its share and no collected
// export failed, not that every export has finished.
//
// The first call starts the shutdown, which runs in the background to its end; cancelling ctx never
// stops it. When ctx has a deadline, each provider's step is bounded by a share of the time left when
// it starts: that time divided by the steps left, at least shutdownStepFloor, so a step that finishes
// early leaves its time to the next, and a step that stalls on its collector ends with its share
// spent, its error joined to the result, and the next step still runs. An expired deadline gives
// every step shutdownStepFloor. When ctx has no deadline, the steps are bounded only by the SDK's own
// export timeouts; a writer or exporter that blocks forever holds the shutdown forever.
//
// ctx also bounds how long a caller waits: when ctx ends first, Shutdown returns its error and the
// shutdown carries on. Every call, the first and any later or concurrent one, waits for the same
// shutdown and returns its result. A disabled or nil Telemetry has nothing to shut down and returns
// nil at once.
func (t *Telemetry) Shutdown(ctx context.Context) error {
	if t == nil || len(t.shutdowns) == 0 {
		return nil
	}

	t.shutdownOnce.Do(func() {
		done := make(chan struct{})
		t.shutdownDone = done

		go func() {
			defer close(done)

			t.shutdownErr = t.shutdown(ctx)
		}()
	})

	select {
	case <-t.shutdownDone:
		return t.shutdownErr
	default:
	}

	select {
	case <-t.shutdownDone:
		return t.shutdownErr
	case <-ctx.Done():
		return fmt.Errorf("telemetry: shut down: %w", ctx.Err())
	}
}

// shutdownStepFloor is the least time a shutdown step gets when ctx has a deadline, so that a
// deadline already spent still lets each provider stop its processors and attempt its final export.
const shutdownStepFloor = 100 * time.Millisecond

// shutdown runs every shutdown step and collects the export errors of the final flush. The steps run
// under ctx's values but never under its cancellation; ctx's deadline only sizes each step's bound.
func (t *Telemetry) shutdown(ctx context.Context) error {
	if t.exportErrors != nil {
		t.exportErrors.collect()
	}

	base := context.WithoutCancel(ctx)
	deadline, bounded := ctx.Deadline()

	var errs []error
	for i, s := range t.shutdowns {
		stepCtx, cancel := base, context.CancelFunc(func() {})
		if bounded {
			now := time.Now()
			share := max(deadline.Sub(now)/time.Duration(len(t.shutdowns)-i), shutdownStepFloor)
			stepCtx, cancel = context.WithDeadline(base, now.Add(share))
		}

		err := s.fn(stepCtx)
		cancel()

		if err != nil {
			errs = append(errs, fmt.Errorf("telemetry: shut down %s: %w", s.signal, err))
		}
	}

	t.httpClients.closeIdleConnections()

	if t.exportErrors != nil {
		errs = append(errs, t.exportErrors.collected())
	}

	return errors.Join(errs...)
}

// SetGlobal sets the OpenTelemetry global tracer, meter and logger providers to t's and the global
// propagator to W3C trace context and baggage, for libraries that read the globals. When
// WithErrorHandler set a handler, it also becomes the global error handler, which receives the SDK's
// errors that are not export errors. A tool calls SetGlobal at most once per process.
func (t *Telemetry) SetGlobal() {
	otel.SetTracerProvider(t.TracerProvider())
	otel.SetMeterProvider(t.MeterProvider())
	otel.SetLoggerProvider(t.LoggerProvider())
	otel.SetTextMapPropagator(t.Propagator())

	if t != nil && t.errorHandler != nil {
		otel.SetErrorHandler(otel.ErrorHandlerFunc(t.errorHandler))
	}
}

// spanExporter sends the errors of ExportSpans to sink instead of the SDK, which would pass them to
// the global error handler, and passes each span's error text through redact first.
type spanExporter struct {
	sdktrace.SpanExporter

	sink *exportErrors

	// timeout bounds each export when non-zero.
	timeout time.Duration

	// redact is the function of WithSpanErrorText; nil exports the spans as they are.
	redact func(string) string
}

func (e spanExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	ctx, cancel := withTimeout(ctx, e.timeout)
	defer cancel()

	if e.redact != nil {
		spans = redactSpans(spans, e.redact)
	}

	if err := e.SpanExporter.ExportSpans(ctx, spans); err != nil {
		e.sink.report(ctx, "traces", err)
	}

	return nil
}

// metricExporter sends the errors of Export to sink instead of the SDK, which would pass them to the
// global error handler.
type metricExporter struct {
	sdkmetric.Exporter

	sink *exportErrors

	// timeout bounds each export when non-zero.
	timeout time.Duration
}

func (e metricExporter) Export(ctx context.Context, rm *metricdata.ResourceMetrics) error {
	ctx, cancel := withTimeout(ctx, e.timeout)
	defer cancel()

	if err := e.Exporter.Export(ctx, rm); err != nil {
		e.sink.report(ctx, "metrics", err)
	}

	return nil
}

// logExporter sends the errors of Export to sink instead of the SDK, which would pass them to the
// global error handler.
type logExporter struct {
	sdklog.Exporter

	sink *exportErrors

	// timeout bounds each export when non-zero.
	timeout time.Duration
}

func (e logExporter) Export(ctx context.Context, records []sdklog.Record) error {
	ctx, cancel := withTimeout(ctx, e.timeout)
	defer cancel()

	if err := e.Exporter.Export(ctx, records); err != nil {
		e.sink.report(ctx, "logs", err)
	}

	return nil
}

// withTimeout returns ctx bounded by timeout, or ctx unchanged when timeout is zero.
func withTimeout(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if timeout == 0 {
		return ctx, func() {}
	}

	return context.WithTimeout(ctx, timeout)
}

// exportErrors is where the exporter wrappers send export errors. Each goes, redacted and on one
// line, to handler, and also to the collected errors once collect has been called, so that Shutdown
// reports a final flush that fails.
type exportErrors struct {
	handler func(error)
	redact  *strings.Replacer

	mu         sync.Mutex
	collecting bool
	errs       []error
}

// report hands the error of exporting signal under ctx to the handler, and keeps it while
// collecting. An error of an export whose ctx was cancelled is not kept: PeriodicReader.Shutdown
// cancels an in-flight periodic export before its final one, whose context only the step's deadline
// can end while the step runs, and an export that runs into that deadline is kept.
func (s *exportErrors) report(ctx context.Context, signal string, err error) {
	err = s.sanitise(fmt.Errorf("telemetry: export %s: %w", signal, err))

	if s.handler != nil {
		s.handler(err)
	}

	if errors.Is(ctx.Err(), context.Canceled) {
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.collecting {
		s.errs = append(s.errs, err)
	}
}

// sanitise returns err with its credentials redacted and its control characters escaped. When
// redaction changes the text, the result wraps only the context error err carries, if any, so that
// walking its chain finds no credential.
func (s *exportErrors) sanitise(err error) error {
	raw := err.Error()

	redacted := raw
	if s.redact != nil {
		redacted = s.redact.Replace(raw)
	}

	if redacted == raw {
		return exportError{msg: escapeControl(redacted), err: err}
	}

	var cause error

	switch {
	case errors.Is(err, context.DeadlineExceeded):
		cause = context.DeadlineExceeded
	case errors.Is(err, context.Canceled):
		cause = context.Canceled
	}

	return exportError{msg: escapeControl(redacted), err: cause}
}

// escapeControl returns s with every control character written as its Go escape, \n or \x01, so
// that the text is one line.
func escapeControl(s string) string {
	if !strings.ContainsFunc(s, unicode.IsControl) {
		return s
	}

	var b strings.Builder

	for _, r := range s {
		if !unicode.IsControl(r) {
			b.WriteRune(r)
			continue
		}

		q := strconv.QuoteRune(r)
		b.WriteString(q[1 : len(q)-1])
	}

	return b.String()
}

// collect makes report keep every later error.
func (s *exportErrors) collect() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.collecting = true
}

// collected returns the errors kept since collect, joined.
func (s *exportErrors) collected() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	return errors.Join(s.errs...)
}

// exportError is an export error whose text is sanitised. Unwrap returns the error exportErrors.sanitise
// kept: the exporter's error, a context error, or nil.
type exportError struct {
	msg string
	err error
}

func (e exportError) Error() string { return e.msg }

func (e exportError) Unwrap() error { return e.err }

// headerVariables are the environment variables the OTLP exporters read headers from.
func headerVariables() []string {
	return []string{
		"OTEL_EXPORTER_OTLP_HEADERS",
		"OTEL_EXPORTER_OTLP_TRACES_HEADERS",
		"OTEL_EXPORTER_OTLP_METRICS_HEADERS",
		"OTEL_EXPORTER_OTLP_LOGS_HEADERS",
	}
}

// endpointVariables are the environment variables the OTLP exporters read the collector URL from
// when Config.Endpoint is empty.
func endpointVariables() []string {
	return []string{
		"OTEL_EXPORTER_OTLP_ENDPOINT",
		"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT",
		"OTEL_EXPORTER_OTLP_METRICS_ENDPOINT",
		"OTEL_EXPORTER_OTLP_LOGS_ENDPOINT",
	}
}

// newRedactor returns a Replacer of every credential the export errors can carry with [REDACTED],
// or nil when there is none. The credentials are the non-empty values of headers and of the headers
// the environment sets, each also without the scheme before its first space, and the parts of the
// environment's endpoint URLs that can hold one. A header variable is comma-separated key=value
// pairs whose values are URL-escaped; the raw value and its path- and query-unescaped forms are
// redacted, the SDK decoding it as a path. Longer values are matched first, so a value that contains
// another is redacted whole.
func newRedactor(headers map[string]string) *strings.Replacer {
	var values []string

	addHeader := func(v string) {
		values = append(values, v)

		if _, token, ok := strings.Cut(v, " "); ok {
			values = append(values, strings.TrimSpace(token))
		}
	}

	for _, v := range headers {
		addHeader(v)
	}

	for _, name := range headerVariables() {
		for pair := range strings.SplitSeq(os.Getenv(name), ",") {
			_, v, ok := strings.Cut(pair, "=")
			if !ok {
				continue
			}

			v = strings.TrimSpace(v)
			addHeader(v)

			if u, err := url.PathUnescape(v); err == nil {
				addHeader(u)
			}

			// The query-unescaped form is redacted whole: a space in it can be a decoded '+', and the
			// part after it is no token.
			if u, err := url.QueryUnescape(v); err == nil {
				values = append(values, u)
			}
		}
	}

	for _, name := range endpointVariables() {
		values = append(values, endpointCredentials(os.Getenv(name))...)
	}

	values = slices.DeleteFunc(values, func(v string) bool { return v == "" })
	if len(values) == 0 {
		return nil
	}

	slices.SortFunc(values, func(a, b string) int { return len(b) - len(a) })

	oldnew := []string{}
	for _, v := range values {
		oldnew = append(oldnew, v, "[REDACTED]")
	}

	return strings.NewReplacer(oldnew...)
}

// endpointCredentials returns the parts of the collector URL raw that can hold a credential and that
// the SDK's errors, which name the request URL, can carry: the user information, the query and a path
// other than "/" and the otlp_http signal paths, in decoded and escaped form. A raw that does not parse
// has none.
func endpointCredentials(raw string) []string {
	u, err := url.Parse(raw)
	if err != nil {
		return nil
	}

	var parts []string

	if u.User != nil {
		parts = append(parts, u.User.String())

		if p, ok := u.User.Password(); ok {
			parts = append(parts, p)
		}
	}

	parts = append(parts, u.RawQuery)

	switch u.Path {
	case "", "/", "/v1/traces", "/v1/metrics", "/v1/logs":
	default:
		parts = append(parts, u.Path, u.EscapedPath())
	}

	return parts
}
