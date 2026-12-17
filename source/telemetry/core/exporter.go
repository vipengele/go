package telemetry

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"

	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploggrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/exporters/stdout/stdoutlog"
	"go.opentelemetry.io/otel/exporters/stdout/stdoutmetric"
	"go.opentelemetry.io/otel/exporters/stdout/stdouttrace"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// Option configures what a Config does not hold: the credentials a collector requires, the writer of
// the stdout exporter and the sink of export errors.
type Option func(*options)

// options is what the Options given to New set.
type options struct {
	headers      map[string]string
	writer       io.Writer
	errorHandler func(error)
}

// WithHeaders sets the headers sent with every OTLP export, such as the credentials a collector
// requires. They override OTEL_EXPORTER_OTLP_HEADERS and are never logged. Later calls add to and
// replace the headers of earlier ones.
func WithHeaders(headers map[string]string) Option {
	return func(o *options) {
		if o.headers == nil {
			o.headers = make(map[string]string, len(headers))
		}

		maps.Copy(o.headers, headers)
	}
}

// WithWriter sets where the stdout exporter writes. The default is os.Stdout; a nil writer keeps it.
func WithWriter(w io.Writer) Option {
	return func(o *options) {
		if w != nil {
			o.writer = w
		}
	}
}

// newOptions applies opts over the defaults.
func newOptions(opts []Option) options {
	o := options{writer: os.Stdout}
	for _, opt := range opts {
		opt(&o)
	}

	return o
}

// exporters holds one exporter per signal the Config switches on; a signal that is off, and every
// signal of ExporterNone, holds nil. The metric exporter is wrapped in a periodic reader by its
// caller, at the Config's MetricsInterval.
type exporters struct {
	span   sdktrace.SpanExporter
	metric sdkmetric.Exporter
	log    sdklog.Exporter
}

// buildExporters builds the exporter of each signal cfg switches on. OTLP exporters connect lazily,
// so a collector that is down does not fail the build. When one exporter fails, those already built
// are shut down. A constructor that fails may return a typed nil pointer, so its result is stored only
// on success: a typed nil in an exporter field would be shut down as if it were built.
func buildExporters(ctx context.Context, cfg Config, o options) (exporters, error) {
	var e exporters

	if cfg.Exporter == ExporterNone {
		return e, nil
	}

	if cfg.Traces {
		x, err := newSpanExporter(ctx, cfg, o)
		if err != nil {
			return exporters{}, errors.Join(fmt.Errorf("telemetry: trace exporter: %w", err), e.shutdown(ctx))
		}

		e.span = x
	}

	if cfg.Metrics {
		x, err := newMetricExporter(ctx, cfg, o)
		if err != nil {
			return exporters{}, errors.Join(fmt.Errorf("telemetry: metric exporter: %w", err), e.shutdown(ctx))
		}

		e.metric = x
	}

	if cfg.Logs {
		x, err := newLogExporter(ctx, cfg, o)
		if err != nil {
			return exporters{}, errors.Join(fmt.Errorf("telemetry: log exporter: %w", err), e.shutdown(ctx))
		}

		e.log = x
	}

	return e, nil
}

// shutdown shuts down every exporter e holds.
func (e exporters) shutdown(ctx context.Context) error {
	var errs []error
	if e.span != nil {
		errs = append(errs, e.span.Shutdown(ctx))
	}

	if e.metric != nil {
		errs = append(errs, e.metric.Shutdown(ctx))
	}

	if e.log != nil {
		errs = append(errs, e.log.Shutdown(ctx))
	}

	return errors.Join(errs...)
}

func newSpanExporter(ctx context.Context, cfg Config, o options) (sdktrace.SpanExporter, error) {
	switch cfg.Exporter {
	case ExporterOTLPGRPC:
		var opts []otlptracegrpc.Option
		if cfg.Endpoint != "" {
			opts = append(opts, otlptracegrpc.WithEndpoint(cfg.Endpoint))
		}

		if cfg.Insecure {
			opts = append(opts, otlptracegrpc.WithInsecure())
		}

		if len(o.headers) > 0 {
			opts = append(opts, otlptracegrpc.WithHeaders(o.headers))
		}

		return otlptracegrpc.New(ctx, opts...)
	case ExporterOTLPHTTP:
		var opts []otlptracehttp.Option
		if cfg.Endpoint != "" {
			opts = append(opts, otlptracehttp.WithEndpoint(cfg.Endpoint))
		}

		if cfg.Insecure {
			opts = append(opts, otlptracehttp.WithInsecure())
		}

		if len(o.headers) > 0 {
			opts = append(opts, otlptracehttp.WithHeaders(o.headers))
		}

		return otlptracehttp.New(ctx, opts...)
	case ExporterStdout:
		return stdouttrace.New(stdouttrace.WithWriter(o.writer))
	default:
		return nil, unknownExporter(cfg.Exporter)
	}
}

func newMetricExporter(ctx context.Context, cfg Config, o options) (sdkmetric.Exporter, error) {
	switch cfg.Exporter {
	case ExporterOTLPGRPC:
		var opts []otlpmetricgrpc.Option
		if cfg.Endpoint != "" {
			opts = append(opts, otlpmetricgrpc.WithEndpoint(cfg.Endpoint))
		}

		if cfg.Insecure {
			opts = append(opts, otlpmetricgrpc.WithInsecure())
		}

		if len(o.headers) > 0 {
			opts = append(opts, otlpmetricgrpc.WithHeaders(o.headers))
		}

		return otlpmetricgrpc.New(ctx, opts...)
	case ExporterOTLPHTTP:
		var opts []otlpmetrichttp.Option
		if cfg.Endpoint != "" {
			opts = append(opts, otlpmetrichttp.WithEndpoint(cfg.Endpoint))
		}

		if cfg.Insecure {
			opts = append(opts, otlpmetrichttp.WithInsecure())
		}

		if len(o.headers) > 0 {
			opts = append(opts, otlpmetrichttp.WithHeaders(o.headers))
		}

		return otlpmetrichttp.New(ctx, opts...)
	case ExporterStdout:
		return stdoutmetric.New(stdoutmetric.WithWriter(o.writer))
	default:
		return nil, unknownExporter(cfg.Exporter)
	}
}

func newLogExporter(ctx context.Context, cfg Config, o options) (sdklog.Exporter, error) {
	switch cfg.Exporter {
	case ExporterOTLPGRPC:
		var opts []otlploggrpc.Option
		if cfg.Endpoint != "" {
			opts = append(opts, otlploggrpc.WithEndpoint(cfg.Endpoint))
		}

		if cfg.Insecure {
			opts = append(opts, otlploggrpc.WithInsecure())
		}

		if len(o.headers) > 0 {
			opts = append(opts, otlploggrpc.WithHeaders(o.headers))
		}

		return otlploggrpc.New(ctx, opts...)
	case ExporterOTLPHTTP:
		var opts []otlploghttp.Option
		if cfg.Endpoint != "" {
			opts = append(opts, otlploghttp.WithEndpoint(cfg.Endpoint))
		}

		if cfg.Insecure {
			opts = append(opts, otlploghttp.WithInsecure())
		}

		if len(o.headers) > 0 {
			opts = append(opts, otlploghttp.WithHeaders(o.headers))
		}

		return otlploghttp.New(ctx, opts...)
	case ExporterStdout:
		return stdoutlog.New(stdoutlog.WithWriter(o.writer))
	default:
		return nil, unknownExporter(cfg.Exporter)
	}
}

func unknownExporter(e Exporter) error {
	return fmt.Errorf("unknown exporter %q", e)
}
