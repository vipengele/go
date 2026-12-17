package telemetry

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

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
	"google.golang.org/grpc/credentials/insecure"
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
// replace the headers of earlier ones. Header names are case-insensitive: they are stored in lower
// case, so a later call replaces an earlier header whatever its casing, and one map holding a name in
// two casings sends either value.
func WithHeaders(headers map[string]string) Option {
	return func(o *options) {
		if o.headers == nil {
			o.headers = make(map[string]string, len(headers))
		}

		for k, v := range headers {
			o.headers[strings.ToLower(k)] = v
		}
	}
}

// WithWriter sets where the stdout exporter writes. The default is os.Stdout; a nil writer keeps it.
// The writer need not be safe for concurrent use: the three signals' exporters write through one lock.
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

// syncWriter serialises the writes of the stdout exporters, which export from separate goroutines.
type syncWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.w.Write(p)
}

// exporters holds one exporter per signal the Config switches on; a signal that is off, and every
// signal of ExporterNone, holds nil. The metric exporter is wrapped in a periodic reader by its
// caller, at the Config's MetricsInterval.
type exporters struct {
	span   sdktrace.SpanExporter
	metric sdkmetric.Exporter
	log    sdklog.Exporter
}

// constructors builds the exporter of each signal. New uses defaultConstructors; a test substitutes
// a failing constructor to observe the rollback of the exporters already built.
type constructors struct {
	span   func(context.Context, Config, options) (sdktrace.SpanExporter, error)
	metric func(context.Context, Config, options) (sdkmetric.Exporter, error)
	log    func(context.Context, Config, options) (sdklog.Exporter, error)
}

// defaultConstructors returns the constructors of the configured exporters.
func defaultConstructors() constructors {
	return constructors{span: newSpanExporter, metric: newMetricExporter, log: newLogExporter}
}

// buildExporters builds the exporter of each signal cfg switches on with c. OTLP exporters connect
// lazily, so a collector that is down does not fail the build. When one exporter fails, those already
// built are shut down. A constructor that fails may return a typed nil pointer, so its result is
// stored only on success: a typed nil in an exporter field would be shut down as if it were built.
func buildExporters(ctx context.Context, cfg Config, o options, c constructors) (exporters, error) {
	var e exporters

	if cfg.Exporter == ExporterNone {
		return e, nil
	}

	if cfg.Exporter == ExporterStdout {
		// o is a copy, so the caller's options keep their writer.
		o.writer = &syncWriter{w: o.writer}
	}

	if cfg.Traces {
		x, err := c.span(ctx, cfg, o)
		if err != nil {
			return exporters{}, errors.Join(fmt.Errorf("telemetry: trace exporter: %w", err), e.shutdown(ctx))
		}

		e.span = x
	}

	if cfg.Metrics {
		x, err := c.metric(ctx, cfg, o)
		if err != nil {
			return exporters{}, errors.Join(fmt.Errorf("telemetry: metric exporter: %w", err), e.shutdown(ctx))
		}

		e.metric = x
	}

	if cfg.Logs {
		x, err := c.log(ctx, cfg, o)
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

		switch {
		case cfg.Endpoint != "":
			u, err := endpointURL(cfg, "")
			if err != nil {
				return nil, err
			}

			opts = append(opts, otlptracegrpc.WithEndpointURL(u))
		case cfg.Insecure:
			opts = append(opts, otlptracegrpc.WithInsecure())
		}

		// The insecure flag alone loses to the credentials OTEL_EXPORTER_OTLP_CERTIFICATE makes the SDK
		// build, which would attempt a TLS handshake with a plaintext collector; explicit insecure
		// credentials outrank them.
		if cfg.Insecure {
			opts = append(opts, otlptracegrpc.WithTLSCredentials(insecure.NewCredentials()))
		}

		if len(o.headers) > 0 {
			opts = append(opts, otlptracegrpc.WithHeaders(o.headers))
		}

		return otlptracegrpc.New(ctx, opts...)
	case ExporterOTLPHTTP:
		opts := []otlptracehttp.Option{otlptracehttp.WithHTTPClient(newHTTPClient())}

		switch {
		case cfg.Endpoint != "":
			u, err := endpointURL(cfg, "/v1/traces")
			if err != nil {
				return nil, err
			}

			opts = append(opts, otlptracehttp.WithEndpointURL(u))
		case cfg.Insecure:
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

		switch {
		case cfg.Endpoint != "":
			u, err := endpointURL(cfg, "")
			if err != nil {
				return nil, err
			}

			opts = append(opts, otlpmetricgrpc.WithEndpointURL(u))
		case cfg.Insecure:
			opts = append(opts, otlpmetricgrpc.WithInsecure())
		}

		// Insecure credentials outrank the ones OTEL_EXPORTER_OTLP_CERTIFICATE makes the SDK build.
		if cfg.Insecure {
			opts = append(opts, otlpmetricgrpc.WithTLSCredentials(insecure.NewCredentials()))
		}

		if len(o.headers) > 0 {
			opts = append(opts, otlpmetricgrpc.WithHeaders(o.headers))
		}

		return otlpmetricgrpc.New(ctx, opts...)
	case ExporterOTLPHTTP:
		opts := []otlpmetrichttp.Option{otlpmetrichttp.WithHTTPClient(newHTTPClient())}

		switch {
		case cfg.Endpoint != "":
			u, err := endpointURL(cfg, "/v1/metrics")
			if err != nil {
				return nil, err
			}

			opts = append(opts, otlpmetrichttp.WithEndpointURL(u))
		case cfg.Insecure:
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

		switch {
		case cfg.Endpoint != "":
			u, err := endpointURL(cfg, "")
			if err != nil {
				return nil, err
			}

			opts = append(opts, otlploggrpc.WithEndpointURL(u))
		case cfg.Insecure:
			opts = append(opts, otlploggrpc.WithInsecure())
		}

		// Insecure credentials outrank the ones OTEL_EXPORTER_OTLP_CERTIFICATE makes the SDK build.
		if cfg.Insecure {
			opts = append(opts, otlploggrpc.WithTLSCredentials(insecure.NewCredentials()))
		}

		if len(o.headers) > 0 {
			opts = append(opts, otlploggrpc.WithHeaders(o.headers))
		}

		return otlploggrpc.New(ctx, opts...)
	case ExporterOTLPHTTP:
		opts := []otlploghttp.Option{otlploghttp.WithHTTPClient(newHTTPClient())}

		switch {
		case cfg.Endpoint != "":
			u, err := endpointURL(cfg, "/v1/logs")
			if err != nil {
				return nil, err
			}

			opts = append(opts, otlploghttp.WithEndpointURL(u))
		case cfg.Insecure:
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

// endpointURL returns the URL of cfg.Endpoint followed by path, https unless cfg.Insecure. Passed with
// WithEndpointURL, it replaces the scheme, host, path and transport security the OTEL_EXPORTER_OTLP_*
// variables set, so a plaintext endpoint in the environment never downgrades insecure: false. The SDK
// ignores a URL it cannot parse and keeps the variables' endpoint, so such an endpoint is an error.
func endpointURL(cfg Config, path string) (string, error) {
	scheme := "https"
	if cfg.Insecure {
		scheme = "http"
	}

	raw := scheme + "://" + cfg.Endpoint + path

	u, err := url.Parse(raw)
	if err != nil || u.Host != cfg.Endpoint {
		return "", errors.New("endpoint is not a valid host:port")
	}

	return raw, nil
}

// newHTTPClient returns the client of the OTLP/HTTP exporters. It follows no redirect, since a
// redirect replays the export and its WithHeaders credentials to wherever the response points; the
// 3xx response is an export failure instead.
func newHTTPClient() *http.Client {
	return &http.Client{
		Transport: http.DefaultTransport.(*http.Transport).Clone(),
		Timeout:   10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func unknownExporter(e Exporter) error {
	return fmt.Errorf("unknown exporter %q", e)
}
