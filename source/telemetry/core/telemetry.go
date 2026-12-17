package telemetry

import (
	"context"
	"errors"
	"fmt"
	"sync"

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

	// shutdowns runs in order: traces, then metrics, then logs.
	shutdowns []shutdownStep

	shutdownOnce sync.Once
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

	sink := o.errorHandler
	if sink == nil {
		sink = func(error) {}
	}

	// The service name overrides the one OTEL_SERVICE_NAME or OTEL_RESOURCE_ATTRIBUTES sets.
	res, err := resource.Merge(resource.Default(), resource.NewSchemaless(semconv.ServiceName(cfg.ServiceName)))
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

	if cfg.Traces {
		tpOpts := []sdktrace.TracerProviderOption{
			sdktrace.WithResource(res),
			sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.TraceIDRatioBased(cfg.SampleRatio))),
		}
		if e.span != nil {
			tpOpts = append(tpOpts, sdktrace.WithBatcher(spanExporter{e.span, sink}))
		}

		tp := sdktrace.NewTracerProvider(tpOpts...)
		t.tracerProvider = tp
		t.shutdowns = append(t.shutdowns, shutdownStep{"traces", tp.Shutdown})
	}

	if cfg.Metrics {
		mpOpts := []sdkmetric.Option{sdkmetric.WithResource(res)}
		if e.metric != nil {
			mpOpts = append(mpOpts, sdkmetric.WithReader(sdkmetric.NewPeriodicReader(
				metricExporter{e.metric, sink}, sdkmetric.WithInterval(cfg.MetricsInterval))))
		}

		mp := sdkmetric.NewMeterProvider(mpOpts...)
		t.meterProvider = mp
		t.shutdowns = append(t.shutdowns, shutdownStep{"metrics", mp.Shutdown})
	}

	if cfg.Logs {
		lpOpts := []sdklog.LoggerProviderOption{sdklog.WithResource(res)}
		if e.log != nil {
			lpOpts = append(lpOpts, sdklog.WithProcessor(sdklog.NewBatchProcessor(logExporter{e.log, sink})))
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

// Shutdown flushes and shuts down the providers within ctx: traces, then metrics, then logs. It
// returns the errors of every provider joined; a ctx that ends first makes Shutdown return without
// waiting for the exports still running. Only the first call shuts down; later calls return its result. A disabled or nil Telemetry
// has nothing to shut down.
func (t *Telemetry) Shutdown(ctx context.Context) error {
	if t == nil {
		return nil
	}

	t.shutdownOnce.Do(func() {
		var errs []error
		for _, s := range t.shutdowns {
			if err := s.fn(ctx); err != nil {
				errs = append(errs, fmt.Errorf("telemetry: shut down %s: %w", s.signal, err))
			}
		}

		t.shutdownErr = errors.Join(errs...)
	})

	return t.shutdownErr
}

// SetGlobal sets the OpenTelemetry global tracer, meter and logger providers to t's and the global
// propagator to W3C trace context and baggage, for libraries that read the globals. When
// WithErrorHandler set a handler, it also becomes the global error handler, which receives the SDK's
// errors that are not export errors. A tool calls SetGlobal at most once per process.
func (t *Telemetry) SetGlobal() {
	otel.SetTracerProvider(t.TracerProvider())
	otel.SetMeterProvider(t.MeterProvider())
	otel.SetLoggerProvider(t.LoggerProvider())
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{}, propagation.Baggage{}))

	if t != nil && t.errorHandler != nil {
		otel.SetErrorHandler(otel.ErrorHandlerFunc(t.errorHandler))
	}
}

// spanExporter sends the errors of ExportSpans to sink instead of the SDK, which would pass them to
// the global error handler.
type spanExporter struct {
	sdktrace.SpanExporter

	sink func(error)
}

func (e spanExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	if err := e.SpanExporter.ExportSpans(ctx, spans); err != nil {
		e.sink(fmt.Errorf("telemetry: export traces: %w", err))
	}

	return nil
}

// metricExporter sends the errors of Export to sink instead of the SDK, which would pass them to the
// global error handler.
type metricExporter struct {
	sdkmetric.Exporter

	sink func(error)
}

func (e metricExporter) Export(ctx context.Context, rm *metricdata.ResourceMetrics) error {
	if err := e.Exporter.Export(ctx, rm); err != nil {
		e.sink(fmt.Errorf("telemetry: export metrics: %w", err))
	}

	return nil
}

// logExporter sends the errors of Export to sink instead of the SDK, which would pass them to the
// global error handler.
type logExporter struct {
	sdklog.Exporter

	sink func(error)
}

func (e logExporter) Export(ctx context.Context, records []sdklog.Record) error {
	if err := e.Exporter.Export(ctx, records); err != nil {
		e.sink(fmt.Errorf("telemetry: export logs: %w", err))
	}

	return nil
}
