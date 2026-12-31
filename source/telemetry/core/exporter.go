package telemetry

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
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

// Option configures what a Config does not hold, such as resource attributes, the credentials a
// collector requires, the writer of the stdout exporter and the sink of export errors.
type Option func(*options)

// options is what the Options given to New set.
type options struct {
	resourceAttributes []attribute.KeyValue

	headers      map[string]string
	writer       io.Writer
	errorHandler func(error)

	// spanErrorText rewrites the error text of every span before export; nil leaves it unchanged.
	spanErrorText func(string) string

	// httpClients builds the clients of the OTLP/HTTP exporters; buildExporters sets it for
	// ExporterOTLPHTTP.
	httpClients *httpClients
}

// WithResourceAttributes adds attributes to the resource shared by traces, metrics and logs.
// It copies attrs. Later values for a key override earlier ones and the SDK defaults, including
// OTEL_RESOURCE_ATTRIBUTES. Config.ServiceName always sets service.name.
func WithResourceAttributes(attrs ...attribute.KeyValue) Option {
	attrs = slices.Clone(attrs)

	return func(o *options) {
		o.resourceAttributes = append(o.resourceAttributes, attrs...)
	}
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

// WithSpanErrorText sets the function every span's error text goes through before export, whichever
// tracer started the span: the description of a span whose status is Error, and the
// exception.message attribute of every event named exception, the event RecordError adds. A function
// returning "" drops the text: the description is empty and exception.message is removed, while
// exception.type is kept. exception.stacktrace is not rewritten. A nil function, or omitting the
// option, exports spans unchanged.
//
// The function is called from the goroutines that export, so it must be safe for concurrent use. It
// acts at export, so a span processor or reader inside the process still sees the raw text. This
// package holds no redaction rules; the caller supplies them, such as those of
// go.vipengele.org/commons/redaction.
func WithSpanErrorText(redact func(string) string) Option {
	return func(o *options) {
		o.spanErrorText = redact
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

	// httpClients holds the transports of the OTLP/HTTP exporters, nil for every other exporter.
	httpClients *httpClients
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

	// o is a copy, so the caller's options keep their writer and clients.
	switch cfg.Exporter {
	case ExporterStdout:
		o.writer = &syncWriter{w: o.writer}
	case ExporterOTLPHTTP:
		o.httpClients = &httpClients{}
		e.httpClients = o.httpClients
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

// shutdown shuts down every exporter e holds, then closes the idle connections of its transports.
func (e exporters) shutdown(ctx context.Context) error {
	defer e.httpClients.closeIdleConnections()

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
		client, err := o.httpClients.client(cfg, "TRACES")
		if err != nil {
			return nil, err
		}

		// client carries the TLS configuration. The one the SDK reads from the certificate variables
		// would fail the constructor of a plaintext endpoint, so it is cleared.
		opts := []otlptracehttp.Option{otlptracehttp.WithHTTPClient(client), otlptracehttp.WithTLSClientConfig(nil)}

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
		client, err := o.httpClients.client(cfg, "METRICS")
		if err != nil {
			return nil, err
		}

		// client carries the TLS configuration. The one the SDK reads from the certificate variables
		// would fail the constructor of a plaintext endpoint, so it is cleared.
		opts := []otlpmetrichttp.Option{otlpmetrichttp.WithHTTPClient(client), otlpmetrichttp.WithTLSClientConfig(nil)}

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
		client, err := o.httpClients.client(cfg, "LOGS")
		if err != nil {
			return nil, err
		}

		// client carries the TLS configuration. The one the SDK reads from the certificate variables
		// would fail the constructor of a plaintext endpoint, so it is cleared.
		opts := []otlploghttp.Option{otlploghttp.WithHTTPClient(client), otlploghttp.WithTLSClientConfig(nil)}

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

// otlpHTTPTimeout bounds one OTLP/HTTP request, and one whole export with its retries.
const otlpHTTPTimeout = 10 * time.Second

// tlsFiles names the files a TLS client configuration is read from: the CA certificate and the client
// certificate and key. The zero value means the transport's defaults, the system roots and no client
// certificate.
type tlsFiles struct {
	ca, cert, key string
}

// httpClients builds the clients of the OTLP/HTTP exporters, over one transport per distinct TLS
// configuration, so signals that share their certificate variables share their connections. It is
// not safe for concurrent use; buildExporters builds the exporters one after the other.
type httpClients struct {
	transports map[tlsFiles]*http.Transport
}

// client returns the client of the OTLP/HTTP exporter of signal (TRACES, METRICS or LOGS). It follows
// no redirect, since a redirect replays the export and its WithHeaders credentials to wherever the
// response points; the 3xx response is an export failure instead.
//
// Its transport shares nothing with http.DefaultTransport, which a host may have replaced or given a
// TLS configuration of its own. Unless cfg.Insecure, its TLS configuration is read from the
// environment, as the SDK reads it for a client it builds itself: OTEL_EXPORTER_OTLP_<signal>_CERTIFICATE,
// else OTEL_EXPORTER_OTLP_CERTIFICATE, names the PEM file of the only CAs trusted, in place of the
// system roots; OTEL_EXPORTER_OTLP_<signal>_CLIENT_CERTIFICATE and _CLIENT_KEY, else
// OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE and OTEL_EXPORTER_OTLP_CLIENT_KEY, name the client certificate
// and key, used only when both of a pair are set. A file that cannot be read or parsed is an error.
func (h *httpClients) client(cfg Config, signal string) (*http.Client, error) {
	var files tlsFiles
	if !cfg.Insecure {
		files = tlsFilesFromEnvironment(signal)
	}

	t, ok := h.transports[files]
	if !ok {
		tlsConf, err := files.config()
		if err != nil {
			return nil, err
		}

		t = newHTTPTransport(tlsConf)

		if h.transports == nil {
			h.transports = make(map[tlsFiles]*http.Transport, 1)
		}

		h.transports[files] = t
	}

	return &http.Client{
		Transport: t,
		Timeout:   otlpHTTPTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, nil
}

// closeIdleConnections closes the idle connections of every transport h built. A nil h has none.
func (h *httpClients) closeIdleConnections() {
	if h == nil {
		return
	}

	for _, t := range h.transports {
		t.CloseIdleConnections()
	}
}

// otlpHTTPDialTimeout and otlpHTTPKeepAlive are the dialer settings of the transports newHTTPTransport
// builds, those of http.DefaultTransport's documented defaults.
const (
	otlpHTTPDialTimeout = 30 * time.Second
	otlpHTTPKeepAlive   = 30 * time.Second
)

// newHTTPTransport returns a transport with the settings of http.DefaultTransport's documented
// defaults and tlsConf, which may be nil.
func newHTTPTransport(tlsConf *tls.Config) *http.Transport {
	return &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   otlpHTTPDialTimeout,
			KeepAlive: otlpHTTPKeepAlive,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		TLSClientConfig:       tlsConf,
	}
}

// tlsFilesFromEnvironment returns the files the certificate variables of signal name, a per-signal
// variable taking precedence over the general one. A client certificate and key are taken as a pair:
// the per-signal pair when both are set, else the general pair when both are set.
func tlsFilesFromEnvironment(signal string) tlsFiles {
	const prefix = "OTEL_EXPORTER_OTLP_"

	var f tlsFiles

	f.ca = os.Getenv(prefix + signal + "_CERTIFICATE")
	if f.ca == "" {
		f.ca = os.Getenv(prefix + "CERTIFICATE")
	}

	for _, p := range []string{prefix + signal + "_", prefix} {
		cert, key := os.Getenv(p+"CLIENT_CERTIFICATE"), os.Getenv(p+"CLIENT_KEY")
		if cert != "" && key != "" {
			f.cert, f.key = cert, key

			break
		}
	}

	return f
}

// config returns the TLS configuration f names, or nil for the zero tlsFiles. Errors name the file,
// never its content.
func (f tlsFiles) config() (*tls.Config, error) {
	if f == (tlsFiles{}) {
		return nil, nil
	}

	c := &tls.Config{MinVersion: tls.VersionTLS12}

	if f.ca != "" {
		b, err := os.ReadFile(f.ca)
		if err != nil {
			return nil, fmt.Errorf("read CA certificate: %w", err)
		}

		c.RootCAs = x509.NewCertPool()
		if !c.RootCAs.AppendCertsFromPEM(b) {
			return nil, fmt.Errorf("CA certificate %s holds no PEM certificate", f.ca)
		}
	}

	if f.cert != "" {
		cert, err := os.ReadFile(f.cert)
		if err != nil {
			return nil, fmt.Errorf("read client certificate: %w", err)
		}

		key, err := os.ReadFile(f.key)
		if err != nil {
			return nil, fmt.Errorf("read client key: %w", err)
		}

		pair, err := tls.X509KeyPair(cert, key)
		if err != nil {
			return nil, fmt.Errorf("client certificate %s and key %s: %w", f.cert, f.key, err)
		}

		c.Certificates = []tls.Certificate{pair}
	}

	return c, nil
}

func unknownExporter(e Exporter) error {
	return fmt.Errorf("unknown exporter %q", e)
}
