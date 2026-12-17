package telemetry

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestBuildExportersBuildsEachEnabledSignal(t *testing.T) {
	t.Parallel()

	signals := []struct {
		name                  string
		traces, metrics, logs bool
	}{
		{"all", true, true, true},
		{"traces", true, false, false},
		{"metrics", false, true, false},
		{"logs", false, false, true},
		{"none", false, false, false},
	}
	for _, kind := range []Exporter{ExporterOTLPGRPC, ExporterOTLPHTTP, ExporterStdout} {
		for _, s := range signals {
			t.Run(string(kind)+"/"+s.name, func(t *testing.T) {
				t.Parallel()

				cfg := validEnabled()
				cfg.Exporter = kind
				cfg.Endpoint = "127.0.0.1:1"
				cfg.Insecure = true
				cfg.Traces, cfg.Metrics, cfg.Logs = s.traces, s.metrics, s.logs

				e, err := buildExporters(t.Context(), cfg, newOptions([]Option{
					WithHeaders(map[string]string{"authorization": "Bearer x"}),
					WithWriter(&bytes.Buffer{}),
				}), defaultConstructors())
				if err != nil {
					t.Fatalf("buildExporters() = %v, want nil", err)
				}

				t.Cleanup(func() {
					// t.Context is cancelled before Cleanup runs.
					if err := e.shutdown(context.Background()); err != nil {
						t.Errorf("shutdown() = %v", err)
					}
				})

				if (e.span != nil) != s.traces || (e.metric != nil) != s.metrics || (e.log != nil) != s.logs {
					t.Errorf("built span %v, metric %v, log %v; want %v, %v, %v",
						e.span != nil, e.metric != nil, e.log != nil, s.traces, s.metrics, s.logs)
				}
			})
		}
	}
}

func TestBuildExportersWithAnEmptyEndpoint(t *testing.T) {
	t.Parallel()

	for _, kind := range []Exporter{ExporterOTLPGRPC, ExporterOTLPHTTP} {
		cfg := validEnabled()
		cfg.Exporter = kind

		e, err := buildExporters(t.Context(), cfg, newOptions(nil), defaultConstructors())
		if err != nil {
			t.Fatalf("buildExporters(%q, empty endpoint) = %v, want nil", kind, err)
		}

		if err := e.shutdown(t.Context()); err != nil {
			t.Errorf("shutdown() = %v", err)
		}
	}
}

func TestBuildExportersNoneBuildsNothing(t *testing.T) {
	t.Parallel()

	cfg := validEnabled()
	cfg.Exporter = ExporterNone

	e, err := buildExporters(t.Context(), cfg, newOptions(nil), defaultConstructors())
	if err != nil {
		t.Fatalf("buildExporters() = %v, want nil", err)
	}

	if e.span != nil || e.metric != nil || e.log != nil || e.httpClients != nil {
		t.Errorf("buildExporters(none) = %+v, want no exporter", e)
	}
}

func TestBuildExportersRejectsAnUnknownExporter(t *testing.T) {
	t.Parallel()

	cfg := validEnabled()
	cfg.Exporter = "jaeger"

	if _, err := buildExporters(t.Context(), cfg, newOptions(nil), defaultConstructors()); err == nil {
		t.Error("buildExporters(jaeger) = nil, want an error")
	}
}

func TestStdoutExporterWritesToTheWriter(t *testing.T) {
	t.Parallel()

	cfg := validEnabled()
	cfg.Exporter = ExporterStdout
	cfg.Traces, cfg.Logs = false, false

	var buf bytes.Buffer

	e, err := buildExporters(t.Context(), cfg, newOptions([]Option{WithWriter(&buf)}), defaultConstructors())
	if err != nil {
		t.Fatalf("buildExporters() = %v, want nil", err)
	}

	if err := e.metric.Export(t.Context(), &metricdata.ResourceMetrics{}); err != nil {
		t.Fatalf("Export() = %v", err)
	}

	if err := e.shutdown(t.Context()); err != nil {
		t.Errorf("shutdown() = %v", err)
	}

	if buf.Len() == 0 {
		t.Error("stdout metric exporter wrote nothing to the writer WithWriter set")
	}
}

// overlapWriter fails t when two writes run at once. Each write holds for a moment, so writes that
// are not serialised overlap.
type overlapWriter struct {
	t        *testing.T
	inFlight atomic.Int32
	out      lockedBuffer
}

func (w *overlapWriter) Write(p []byte) (int, error) {
	if n := w.inFlight.Add(1); n > 1 {
		w.t.Errorf("%d writes in flight at once, want 1", n)
	}
	defer w.inFlight.Add(-1)

	time.Sleep(time.Millisecond)

	return w.out.Write(p)
}

func TestStdoutExportersShareOneLockedWriter(t *testing.T) {
	t.Parallel()

	cfg := validEnabled()
	cfg.Exporter = ExporterStdout
	cfg.Traces, cfg.Metrics, cfg.Logs = true, true, true
	cfg.MetricsInterval = time.Hour

	w := &overlapWriter{t: t}

	tel, err := New(t.Context(), cfg, WithWriter(w))
	if err != nil {
		t.Fatalf("New() = %v, want nil", err)
	}

	tp, ok := tel.TracerProvider().(*sdktrace.TracerProvider)
	if !ok {
		t.Fatalf("TracerProvider() = %T, want *sdktrace.TracerProvider", tel.TracerProvider())
	}

	mp, ok := tel.MeterProvider().(*sdkmetric.MeterProvider)
	if !ok {
		t.Fatalf("MeterProvider() = %T, want *sdkmetric.MeterProvider", tel.MeterProvider())
	}

	lp, ok := tel.LoggerProvider().(*sdklog.LoggerProvider)
	if !ok {
		t.Fatalf("LoggerProvider() = %T, want *sdklog.LoggerProvider", tel.LoggerProvider())
	}

	tracer := tel.TracerProvider().Tracer("t")
	counter, err := tel.MeterProvider().Meter("t").Int64Counter("c")
	if err != nil {
		t.Fatalf("Int64Counter() = %v", err)
	}

	logger := slog.New(NewLogHandler(tel))

	var wg sync.WaitGroup

	// Each round records on every signal, then flushes the three providers at once, so their
	// exporters write concurrently.
	for range 10 {
		for range 5 {
			_, span := tracer.Start(context.Background(), "s")
			span.End()
			counter.Add(context.Background(), 1)
			logger.Info("m")
		}

		for _, flush := range []func(context.Context) error{tp.ForceFlush, mp.ForceFlush, lp.ForceFlush} {
			wg.Go(func() {
				if err := flush(context.Background()); err != nil {
					t.Errorf("ForceFlush() = %v", err)
				}
			})
		}

		wg.Wait()
	}

	if err := tel.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown() = %v", err)
	}

	lines := strings.Split(strings.TrimSpace(w.out.String()), "\n")
	if len(lines) < 3 {
		t.Fatalf("wrote %d lines, want at least one per signal", len(lines))
	}

	for _, l := range lines {
		if !json.Valid([]byte(l)) {
			t.Errorf("output line is not valid JSON: %q", l)
		}
	}
}

func TestOptions(t *testing.T) {
	t.Parallel()

	if got := newOptions(nil); got.writer != os.Stdout || got.headers != nil {
		t.Errorf("newOptions(nil) = %+v, want os.Stdout and no headers", got)
	}

	var buf bytes.Buffer

	in := map[string]string{"a": "1", "b": "1"}
	got := newOptions([]Option{
		WithHeaders(in),
		WithHeaders(map[string]string{"b": "2"}),
		WithHeaders(map[string]string{"authorization": "old"}),
		WithHeaders(map[string]string{"Authorization": "new"}),
		WithWriter(&buf),
		WithWriter(nil),
	})
	in["a"] = "changed"

	if got.headers["a"] != "1" || got.headers["b"] != "2" || got.headers["authorization"] != "new" || len(got.headers) != 3 {
		t.Errorf("headers = %v, want a=1 b=2 authorization=new copied from the caller's maps", got.headers)
	}

	if got.writer != &buf {
		t.Error("WithWriter(nil) replaced the writer an earlier WithWriter set")
	}
}

func TestBuildExportersReturnsTheErrorOfAFailingSignal(t *testing.T) {
	t.Parallel()

	// "%zz" is no URL host, so every OTLP constructor refuses it.
	tests := []struct {
		name                  string
		exporter              Exporter
		traces, metrics, logs bool
		want                  string
	}{
		{"grpc trace", ExporterOTLPGRPC, true, false, false, "telemetry: trace exporter: "},
		{"grpc metric", ExporterOTLPGRPC, false, true, false, "telemetry: metric exporter: "},
		{"grpc log", ExporterOTLPGRPC, false, false, true, "telemetry: log exporter: "},
		{"http trace", ExporterOTLPHTTP, true, false, false, "telemetry: trace exporter: "},
		{"http metric", ExporterOTLPHTTP, false, true, false, "telemetry: metric exporter: "},
		{"http log", ExporterOTLPHTTP, false, false, true, "telemetry: log exporter: "},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cfg := validEnabled()
			cfg.Exporter = tt.exporter
			cfg.Endpoint = "%zz"
			cfg.Traces, cfg.Metrics, cfg.Logs = tt.traces, tt.metrics, tt.logs

			_, err := buildExporters(t.Context(), cfg, newOptions(nil), defaultConstructors())
			if err == nil || !strings.HasPrefix(err.Error(), tt.want) {
				t.Errorf("buildExporters() = %v, want an error starting %q", err, tt.want)
			}
		})
	}
}

type countingSpanExporter struct {
	sdktrace.SpanExporter

	shutdowns *atomic.Int32
}

func (e countingSpanExporter) Shutdown(context.Context) error {
	e.shutdowns.Add(1)

	return nil
}

type countingMetricExporter struct {
	sdkmetric.Exporter

	shutdowns *atomic.Int32
}

func (e countingMetricExporter) Shutdown(context.Context) error {
	e.shutdowns.Add(1)

	return nil
}

func TestBuildExportersShutsDownTheExportersBuiltBeforeAFailure(t *testing.T) {
	t.Parallel()

	errBuild := errors.New("build failed")

	tests := []struct {
		name               string
		metricFails        bool
		want               string
		wantMetricShutdown int32
	}{
		{"metric fails after trace", true, "telemetry: metric exporter: ", 0},
		{"log fails after trace and metric", false, "telemetry: log exporter: ", 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var spanShutdowns, metricShutdowns atomic.Int32

			c := constructors{
				span: func(context.Context, Config, options) (sdktrace.SpanExporter, error) {
					return countingSpanExporter{shutdowns: &spanShutdowns}, nil
				},
				metric: func(context.Context, Config, options) (sdkmetric.Exporter, error) {
					if tt.metricFails {
						return nil, errBuild
					}

					return countingMetricExporter{shutdowns: &metricShutdowns}, nil
				},
				log: func(context.Context, Config, options) (sdklog.Exporter, error) {
					return nil, errBuild
				},
			}

			_, err := buildExporters(t.Context(), validEnabled(), newOptions(nil), c)
			if !errors.Is(err, errBuild) || !strings.HasPrefix(err.Error(), tt.want) {
				t.Errorf("buildExporters() = %v, want %v wrapped after %q", err, errBuild, tt.want)
			}

			if got := spanShutdowns.Load(); got != 1 {
				t.Errorf("span exporter shut down %d times, want 1", got)
			}

			if got := metricShutdowns.Load(); got != tt.wantMetricShutdown {
				t.Errorf("metric exporter shut down %d times, want %d", got, tt.wantMetricShutdown)
			}
		})
	}
}

// exportOnce sends one batch of the signal through e and returns the export's error.
func exportOnce(ctx context.Context, e exporters) error {
	switch {
	case e.span != nil:
		return e.span.ExportSpans(ctx, []sdktrace.ReadOnlySpan{tracetest.SpanStub{Name: "s"}.Snapshot()})
	case e.metric != nil:
		return e.metric.Export(ctx, &metricdata.ResourceMetrics{})
	default:
		var r sdklog.Record
		r.SetBody(attribute.StringValue("l"))

		return e.log.Export(ctx, []sdklog.Record{r})
	}
}

// signalConfigs returns, for kind, one Config per signal with only that signal on.
func signalConfigs(kind Exporter) map[string]Config {
	out := make(map[string]Config, 3)
	for _, name := range []string{"traces", "metrics", "logs"} {
		cfg := validEnabled()
		cfg.Exporter = kind
		cfg.Traces, cfg.Metrics, cfg.Logs = name == "traces", name == "metrics", name == "logs"
		out[name] = cfg
	}

	return out
}

func TestEndpointWithoutInsecureUsesTLSWhateverTheEnvironmentSays(t *testing.T) {
	// t.Setenv rules out t.Parallel.
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://127.0.0.1:1")
	t.Setenv("OTEL_EXPORTER_OTLP_INSECURE", "true")

	for _, kind := range []Exporter{ExporterOTLPGRPC, ExporterOTLPHTTP} {
		for name, cfg := range signalConfigs(kind) {
			t.Run(string(kind)+"/"+name, func(t *testing.T) {
				b := firstByteAtEndpoint(t, func(addr string) Config {
					cfg.Endpoint = addr
					cfg.Insecure = false

					return cfg
				})
				if b != 0x16 {
					t.Errorf("first byte at the endpoint = %q, want a TLS handshake (0x16)", b)
				}
			})
		}
	}
}

func TestInsecureGRPCSendsPlaintextWhateverTheCertificateVariableSays(t *testing.T) {
	// t.Setenv rules out t.Parallel.
	t.Setenv("OTEL_EXPORTER_OTLP_CERTIFICATE", writeSelfSignedCertificate(t))

	for name, cfg := range signalConfigs(ExporterOTLPGRPC) {
		t.Run(name+"/endpoint", func(t *testing.T) {
			b := firstByteAtEndpoint(t, func(addr string) Config {
				cfg.Endpoint = addr
				cfg.Insecure = true

				return cfg
			})
			if b != 'P' {
				t.Errorf("first byte at the endpoint = %q, want the plaintext HTTP/2 preface (P)", b)
			}
		})

		t.Run(name+"/environment endpoint", func(t *testing.T) {
			b := firstByteAtEndpoint(t, func(addr string) Config {
				t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://"+addr)

				cfg.Endpoint = ""
				cfg.Insecure = true

				return cfg
			})
			if b != 'P' {
				t.Errorf("first byte at the endpoint = %q, want the plaintext HTTP/2 preface (P)", b)
			}
		})
	}
}

func TestInsecureHTTPSendsPlaintextWhateverTheCertificateVariableSays(t *testing.T) {
	// t.Setenv rules out t.Parallel.
	t.Setenv("OTEL_EXPORTER_OTLP_CERTIFICATE", writeSelfSignedCertificate(t))

	for name, cfg := range signalConfigs(ExporterOTLPHTTP) {
		t.Run(name, func(t *testing.T) {
			b := firstByteAtEndpoint(t, func(addr string) Config {
				cfg.Endpoint = addr
				cfg.Insecure = true

				return cfg
			})
			if b != 'P' {
				t.Errorf("first byte at the endpoint = %q, want a plaintext POST (P)", b)
			}
		})
	}
}

// firstByteAtEndpoint listens on a local port, builds the exporters of the Config config returns for
// its address, exports once and returns the first byte the exporter sends. 0x16 opens a TLS handshake
// record; plaintext HTTP or HTTP/2 opens with a method or "PRI".
func firstByteAtEndpoint(t *testing.T, config func(addr string) Config) byte {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()

	first := make(chan byte, 1)

	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()

		b := make([]byte, 1)
		if _, err := conn.Read(b); err == nil {
			first <- b[0]
		}
	}()

	e, err := buildExporters(t.Context(), config(ln.Addr().String()), newOptions([]Option{
		WithHeaders(map[string]string{"authorization": "Bearer x"}),
	}), defaultConstructors())
	if err != nil {
		t.Fatalf("buildExporters() = %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})

	go func() {
		defer close(done)

		_ = exportOnce(ctx, e)
	}()

	var b byte

	select {
	case b = <-first:
	case <-time.After(10 * time.Second):
		t.Error("no connection reached the endpoint")
	}

	cancel()
	<-done

	if err := e.shutdown(context.Background()); err != nil {
		t.Logf("shutdown() = %v", err)
	}

	return b
}

// writeSelfSignedCertificate writes a self-signed PEM certificate to a temporary file and returns its
// path.
func writeSelfSignedCertificate(t *testing.T) string {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "collector"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		IsCA:         true,
		KeyUsage:     x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}

	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}

	return path
}

func TestOTLPHTTPRefusesRedirects(t *testing.T) {
	t.Parallel()

	for name, cfg := range signalConfigs(ExporterOTLPHTTP) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var redirected atomic.Int32

			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				redirected.Add(1)

				if r.Header.Get("Authorization") != "" {
					t.Errorf("redirect target received the credential header")
				}
			}))
			defer target.Close()

			var collector atomic.Int32

			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				collector.Add(1)
				http.Redirect(w, r, target.URL+r.URL.Path, http.StatusTemporaryRedirect)
			}))
			defer origin.Close()

			cfg.Endpoint = origin.Listener.Addr().String()
			cfg.Insecure = true

			e, err := buildExporters(t.Context(), cfg, newOptions([]Option{
				WithHeaders(map[string]string{"Authorization": "Bearer x"}),
			}), defaultConstructors())
			if err != nil {
				t.Fatalf("buildExporters() = %v", err)
			}
			defer func() { _ = e.shutdown(context.Background()) }()

			err = exportOnce(t.Context(), e)
			if err == nil || !strings.Contains(err.Error(), "307") {
				t.Errorf("export = %v, want an error naming the 307 response", err)
			}

			if collector.Load() == 0 {
				t.Error("the collector received no request")
			}

			if got := redirected.Load(); got != 0 {
				t.Errorf("redirect target received %d requests, want 0", got)
			}
		})
	}
}

// TestOTLPExportersSendTheHeaders sets an environment variable, so it does not run in parallel.
// Headers given with WithHeaders replace those of OTEL_EXPORTER_OTLP_HEADERS, and without them the
// variable's headers are sent.
func TestOTLPExportersSendTheHeaders(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "x-env=from-env")

	tests := []struct {
		name    string
		opts    []Option
		want    string
		wantVal string
		absent  string
	}{
		{"with headers", []Option{WithHeaders(map[string]string{"X-Option": "from-option"})}, "x-option", "from-option", "x-env"},
		{"without headers", nil, "x-env", "from-env", "x-option"},
	}

	for _, kind := range []Exporter{ExporterOTLPGRPC, ExporterOTLPHTTP} {
		for name, cfg := range signalConfigs(kind) {
			for _, tt := range tests {
				t.Run(string(kind)+"/"+name+"/"+tt.name, func(t *testing.T) {
					got := firstRequestHeaders(t, cfg, tt.opts)

					if v := got.Get(tt.want); v != tt.wantVal {
						t.Errorf("header %s = %q, want %q", tt.want, v, tt.wantVal)
					}

					if v := got.Get(tt.absent); v != "" {
						t.Errorf("header %s = %q, want none", tt.absent, v)
					}
				})
			}
		}
	}
}

// firstRequestHeaders exports one batch with cfg and opts to a plaintext collector that speaks
// HTTP/1.1 and HTTP/2, and returns the headers of the first request it receives.
func firstRequestHeaders(t *testing.T, cfg Config, opts []Option) http.Header {
	t.Helper()

	first := make(chan http.Header, 1)

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case first <- r.Header.Clone():
		default:
		}
	}))
	srv.Config.Protocols = new(http.Protocols)
	srv.Config.Protocols.SetHTTP1(true)
	srv.Config.Protocols.SetUnencryptedHTTP2(true)
	srv.Start()
	defer srv.Close()

	cfg.Endpoint = srv.Listener.Addr().String()
	cfg.Insecure = true

	e, err := buildExporters(t.Context(), cfg, newOptions(opts), defaultConstructors())
	if err != nil {
		t.Fatalf("buildExporters() = %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})

	go func() {
		defer close(done)

		_ = exportOnce(ctx, e)
	}()

	var got http.Header

	select {
	case got = <-first:
	case <-time.After(10 * time.Second):
		t.Error("no request reached the collector")
	}

	cancel()
	<-done

	if err := e.shutdown(context.Background()); err != nil {
		t.Logf("shutdown() = %v", err)
	}

	return got
}

func TestBuildExportersLocksTheWriterOfStdoutOnly(t *testing.T) {
	t.Parallel()

	for _, kind := range []Exporter{ExporterStdout, ExporterOTLPGRPC, ExporterOTLPHTTP} {
		var buf bytes.Buffer

		var got []io.Writer

		record := func(o options) { got = append(got, o.writer) }
		c := constructors{
			span: func(_ context.Context, _ Config, o options) (sdktrace.SpanExporter, error) {
				record(o)

				return nil, nil
			},
			metric: func(_ context.Context, _ Config, o options) (sdkmetric.Exporter, error) {
				record(o)

				return nil, nil
			},
			log: func(_ context.Context, _ Config, o options) (sdklog.Exporter, error) {
				record(o)

				return nil, nil
			},
		}

		cfg := validEnabled()
		cfg.Exporter = kind

		if _, err := buildExporters(t.Context(), cfg, newOptions([]Option{WithWriter(&buf)}), c); err != nil {
			t.Fatalf("buildExporters(%s) = %v", kind, err)
		}

		if len(got) != 3 {
			t.Fatalf("buildExporters(%s) called %d constructors, want 3", kind, len(got))
		}

		for _, w := range got {
			sw, locked := w.(*syncWriter)
			if locked != (kind == ExporterStdout) {
				t.Errorf("%s writer = %T, want a *syncWriter only for stdout", kind, w)
			}

			if locked && (sw.w != &buf || sw != got[0]) {
				t.Errorf("%s writers do not share one lock over the WithWriter writer", kind)
			}

			if !locked && w != &buf {
				t.Errorf("%s writer = %v, want the WithWriter writer", kind, w)
			}
		}
	}
}

func TestHTTPClientTimesOutAfterTenSeconds(t *testing.T) {
	t.Parallel()

	c, err := (&httpClients{}).client(Config{Insecure: true}, "TRACES")
	if err != nil {
		t.Fatalf("client() = %v", err)
	}

	if got := c.Timeout; got != 10*time.Second {
		t.Errorf("Timeout = %v, want 10s", got)
	}
}

func TestHTTPTransportHasTheDefaultTransportSettings(t *testing.T) {
	t.Parallel()

	c, err := (&httpClients{}).client(Config{Insecure: true}, "TRACES")
	if err != nil {
		t.Fatalf("client() = %v", err)
	}

	tr, ok := c.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("Transport = %T, want *http.Transport", c.Transport)
	}

	if tr.MaxIdleConns != 100 || tr.IdleConnTimeout != 90*time.Second ||
		tr.TLSHandshakeTimeout != 10*time.Second || tr.ExpectContinueTimeout != time.Second ||
		!tr.ForceAttemptHTTP2 || tr.Proxy == nil || tr.DialContext == nil {
		t.Errorf("transport = %+v, want http.DefaultTransport's documented settings", tr)
	}

	if otlpHTTPDialTimeout != 30*time.Second || otlpHTTPKeepAlive != 30*time.Second {
		t.Errorf("dial timeout, keep-alive = %v, %v, want 30s, 30s", otlpHTTPDialTimeout, otlpHTTPKeepAlive)
	}
}

func TestHTTPClientsShareATransportPerTLSConfiguration(t *testing.T) {
	// t.Setenv rules out t.Parallel.
	ca := newTestCA(t)
	t.Setenv("OTEL_EXPORTER_OTLP_CERTIFICATE", ca.writePEM(t))
	t.Setenv("OTEL_EXPORTER_OTLP_LOGS_CERTIFICATE", newTestCA(t).writePEM(t))

	var h httpClients

	transport := func(signal string) http.RoundTripper {
		c, err := h.client(Config{}, signal)
		if err != nil {
			t.Fatalf("client(%s) = %v", signal, err)
		}

		return c.Transport
	}

	traces, metrics, logs := transport("TRACES"), transport("METRICS"), transport("LOGS")
	if traces != metrics {
		t.Error("traces and metrics, which share their certificate variables, have distinct transports")
	}

	if logs == traces {
		t.Error("logs, whose certificate variable differs, shares the transport of traces")
	}

	if len(h.transports) != 2 {
		t.Errorf("built %d transports, want 2", len(h.transports))
	}
}

func TestTLSFilesFromEnvironment(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
		want tlsFiles
	}{
		{"none", nil, tlsFiles{}},
		{"general", map[string]string{
			"OTEL_EXPORTER_OTLP_CERTIFICATE":        "ca",
			"OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE": "cert",
			"OTEL_EXPORTER_OTLP_CLIENT_KEY":         "key",
		}, tlsFiles{"ca", "cert", "key"}},
		{"per-signal wins", map[string]string{
			"OTEL_EXPORTER_OTLP_CERTIFICATE":               "ca",
			"OTEL_EXPORTER_OTLP_TRACES_CERTIFICATE":        "tca",
			"OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE":        "cert",
			"OTEL_EXPORTER_OTLP_CLIENT_KEY":                "key",
			"OTEL_EXPORTER_OTLP_TRACES_CLIENT_CERTIFICATE": "tcert",
			"OTEL_EXPORTER_OTLP_TRACES_CLIENT_KEY":         "tkey",
		}, tlsFiles{"tca", "tcert", "tkey"}},
		{"half a per-signal pair keeps the general pair", map[string]string{
			"OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE":        "cert",
			"OTEL_EXPORTER_OTLP_CLIENT_KEY":                "key",
			"OTEL_EXPORTER_OTLP_TRACES_CLIENT_CERTIFICATE": "tcert",
		}, tlsFiles{"", "cert", "key"}},
		{"half a pair is no client certificate", map[string]string{
			"OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE": "cert",
		}, tlsFiles{}},
		{"another signal's variables do not apply", map[string]string{
			"OTEL_EXPORTER_OTLP_LOGS_CERTIFICATE": "lca",
		}, tlsFiles{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// t.Setenv rules out t.Parallel; every variable is set so the host's environment does not leak in.
			for _, sig := range []string{"", "TRACES_", "LOGS_"} {
				for _, v := range []string{"CERTIFICATE", "CLIENT_CERTIFICATE", "CLIENT_KEY"} {
					name := "OTEL_EXPORTER_OTLP_" + sig + v
					t.Setenv(name, tt.env[name])
				}
			}

			if got := tlsFilesFromEnvironment("TRACES"); got != tt.want {
				t.Errorf("tlsFilesFromEnvironment(TRACES) = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestOTLPHTTPFailsOnAnUnusableCertificateFile(t *testing.T) {
	// t.Setenv rules out t.Parallel.
	garbage := filepath.Join(t.TempDir(), "garbage.pem")
	if err := os.WriteFile(garbage, []byte("secret-content"), 0o600); err != nil {
		t.Fatal(err)
	}

	missing := filepath.Join(t.TempDir(), "missing.pem")

	tests := []struct {
		name string
		env  map[string]string
	}{
		{"unreadable CA", map[string]string{"OTEL_EXPORTER_OTLP_CERTIFICATE": missing}},
		{"CA without PEM", map[string]string{"OTEL_EXPORTER_OTLP_CERTIFICATE": garbage}},
		{"unreadable client certificate", map[string]string{
			"OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE": missing, "OTEL_EXPORTER_OTLP_CLIENT_KEY": garbage,
		}},
		{"unreadable client key", map[string]string{
			"OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE": garbage, "OTEL_EXPORTER_OTLP_CLIENT_KEY": missing,
		}},
		{"client pair without PEM", map[string]string{
			"OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE": garbage, "OTEL_EXPORTER_OTLP_CLIENT_KEY": garbage,
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for k, v := range tt.env {
				t.Setenv(k, v)
			}

			cfg := validEnabled()
			cfg.Exporter = ExporterOTLPHTTP
			cfg.Endpoint = "127.0.0.1:1"

			_, err := New(t.Context(), cfg)
			if err == nil {
				t.Fatal("New() = nil, want an error")
			}

			if strings.Contains(err.Error(), "secret-content") {
				t.Errorf("New() = %v, which echoes the file's content", err)
			}
		})
	}
}

// roundTripperFunc is an http.RoundTripper that is not an *http.Transport.
type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// replaceDefaultTransport sets http.DefaultTransport to rt until t ends.
func replaceDefaultTransport(t *testing.T, rt http.RoundTripper) {
	t.Helper()

	old := http.DefaultTransport
	http.DefaultTransport = rt

	t.Cleanup(func() { http.DefaultTransport = old })
}

func TestOTLPHTTPBuildsWhateverTransportTheHostInstalled(t *testing.T) {
	// Replacing http.DefaultTransport rules out t.Parallel.
	old := http.DefaultTransport
	replaceDefaultTransport(t, roundTripperFunc(old.RoundTrip))

	cfg := validEnabled()
	cfg.Exporter = ExporterOTLPHTTP
	cfg.Endpoint = "127.0.0.1:1"
	cfg.Insecure = true

	tel, err := New(t.Context(), cfg)
	if err != nil {
		t.Fatalf("New() = %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	_ = tel.Shutdown(ctx)
}

func TestOTLPHTTPVerifiesTheCollectorWhateverTheHostTransportSkips(t *testing.T) {
	// Replacing http.DefaultTransport rules out t.Parallel.
	replaceDefaultTransport(t, &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, // the host setting under test
	})

	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()

	for name, cfg := range signalConfigs(ExporterOTLPHTTP) {
		t.Run(name, func(t *testing.T) {
			err := exportTo(t, cfg, srv)
			if !errors.As(err, new(*tls.CertificateVerificationError)) {
				t.Errorf("export to a self-signed collector = %v, want a certificate verification error", err)
			}
		})
	}
}

func TestOTLPHTTPTrustsTheCertificateVariableCA(t *testing.T) {
	// t.Setenv rules out t.Parallel.
	ca := newTestCA(t)
	srv := ca.newTLSServer(t, nil)

	t.Setenv("OTEL_EXPORTER_OTLP_CERTIFICATE", ca.writePEM(t))

	for name, cfg := range signalConfigs(ExporterOTLPHTTP) {
		t.Run(name, func(t *testing.T) {
			if err := exportTo(t, cfg, srv); err != nil {
				t.Errorf("export to a collector the configured CA signed = %v, want nil", err)
			}
		})
	}
}

func TestOTLPHTTPTrustsOnlyTheCertificateVariableCA(t *testing.T) {
	// t.Setenv rules out t.Parallel.
	srv := newTestCA(t).newTLSServer(t, nil)

	t.Setenv("OTEL_EXPORTER_OTLP_CERTIFICATE", newTestCA(t).writePEM(t))

	for name, cfg := range signalConfigs(ExporterOTLPHTTP) {
		t.Run(name, func(t *testing.T) {
			err := exportTo(t, cfg, srv)
			if !errors.As(err, new(*tls.CertificateVerificationError)) {
				t.Errorf("export to a collector another CA signed = %v, want a certificate verification error", err)
			}
		})
	}
}

func TestOTLPHTTPPresentsTheClientCertificateVariables(t *testing.T) {
	// t.Setenv rules out t.Parallel.
	ca := newTestCA(t)
	srv := ca.newTLSServer(t, func(c *tls.Config) {
		c.ClientAuth = tls.RequireAndVerifyClientCert
		c.ClientCAs = x509.NewCertPool()
		c.ClientCAs.AddCert(ca.cert)
	})

	certFile, keyFile := ca.writeClientPair(t)

	t.Setenv("OTEL_EXPORTER_OTLP_CERTIFICATE", ca.writePEM(t))
	t.Setenv("OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE", certFile)
	t.Setenv("OTEL_EXPORTER_OTLP_CLIENT_KEY", keyFile)

	for name, cfg := range signalConfigs(ExporterOTLPHTTP) {
		t.Run(name, func(t *testing.T) {
			if err := exportTo(t, cfg, srv); err != nil {
				t.Errorf("export to a collector requiring a client certificate = %v, want nil", err)
			}
		})
	}
}

func TestShutdownClosesTheIdleOTLPHTTPConnections(t *testing.T) {
	t.Parallel()

	closed := make(chan struct{}, 1)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateClosed {
			select {
			case closed <- struct{}{}:
			default:
			}
		}
	}
	srv.Start()
	defer srv.Close()

	cfg := validEnabled()
	cfg.Exporter = ExporterOTLPHTTP
	cfg.Endpoint = srv.Listener.Addr().String()
	cfg.Insecure = true
	cfg.Metrics, cfg.Logs = false, false

	var exportErr atomic.Value

	tel, err := New(t.Context(), cfg, WithErrorHandler(func(err error) { exportErr.Store(err) }))
	if err != nil {
		t.Fatalf("New() = %v", err)
	}

	_, span := tel.TracerProvider().Tracer("t").Start(t.Context(), "s")
	span.End()

	if err := tel.Shutdown(t.Context()); err != nil {
		t.Fatalf("Shutdown() = %v", err)
	}

	if err := exportErr.Load(); err != nil {
		t.Fatalf("export failed: %v", err)
	}

	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Error("the collector's connection was still open 5s after Shutdown")
	}
}

func TestOTLPHTTPExportEndsWithinItsBudget(t *testing.T) {
	t.Parallel()

	var requests atomic.Int32

	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusServiceUnavailable)

			return
		}

		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer srv.Close()
	defer close(release)

	cfg := validEnabled()
	cfg.Exporter = ExporterOTLPHTTP
	cfg.Endpoint = srv.Listener.Addr().String()
	cfg.Insecure = true
	cfg.Metrics, cfg.Logs = false, false

	var exportErr atomic.Value

	tel, err := New(t.Context(), cfg, WithErrorHandler(func(err error) { exportErr.Store(err) }))
	if err != nil {
		t.Fatalf("New() = %v", err)
	}

	_, span := tel.TracerProvider().Tracer("t").Start(t.Context(), "s")
	span.End()

	start := time.Now()

	tp, _ := tel.TracerProvider().(*sdktrace.TracerProvider)
	if err := tp.ForceFlush(context.Background()); err != nil {
		t.Fatalf("ForceFlush() = %v", err)
	}

	if elapsed := time.Since(start); elapsed > otlpHTTPTimeout+3*time.Second {
		t.Errorf("export took %v, want about %v", elapsed, otlpHTTPTimeout)
	}

	if exportErr.Load() == nil {
		t.Error("an export that ran out of its budget reported no error")
	}

	if got := requests.Load(); got < 2 {
		t.Errorf("collector received %d requests, want the retry after the 503", got)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	_ = tel.Shutdown(ctx)
}

// exportTo exports one batch with cfg to the collector srv over TLS and returns the export's error.
func exportTo(t *testing.T, cfg Config, srv *httptest.Server) error {
	t.Helper()

	cfg.Endpoint = srv.Listener.Addr().String()
	cfg.Insecure = false

	e, err := buildExporters(t.Context(), cfg, newOptions(nil), defaultConstructors())
	if err != nil {
		t.Fatalf("buildExporters() = %v", err)
	}

	defer func() { _ = e.shutdown(context.Background()) }()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	return exportOnce(ctx, e)
}

// testCA is a certificate authority that issues certificates for 127.0.0.1.
type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

func newTestCA(t *testing.T) testCA {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}

	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}

	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}

	return testCA{cert: cert, key: key}
}

// writePEM writes the CA's certificate to a temporary PEM file and returns its path.
func (ca testCA) writePEM(t *testing.T) string {
	t.Helper()

	return writeTempFile(t, "ca.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.cert.Raw}))
}

// issue returns a certificate the CA signs for 127.0.0.1, usable by a server and a client.
func (ca testCA) issue(t *testing.T) (certPEM, keyPEM []byte) {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1)},
	}

	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}

	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}

	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
}

// writeClientPair writes a certificate the CA issues and its key to temporary PEM files and returns
// their paths.
func (ca testCA) writeClientPair(t *testing.T) (certFile, keyFile string) {
	t.Helper()

	certPEM, keyPEM := ca.issue(t)

	return writeTempFile(t, "client.pem", certPEM), writeTempFile(t, "client-key.pem", keyPEM)
}

// newTLSServer starts a collector answering 200 over TLS with a certificate the CA issues, its
// configuration adjusted by configure when non-nil, and closes it when t ends.
func (ca testCA) newTLSServer(t *testing.T, configure func(*tls.Config)) *httptest.Server {
	t.Helper()

	certPEM, keyPEM := ca.issue(t)

	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{pair}}

	if configure != nil {
		configure(srv.TLS)
	}

	srv.StartTLS()
	t.Cleanup(srv.Close)

	return srv
}

// writeTempFile writes b to a file named name in a temporary directory and returns its path.
func writeTempFile(t *testing.T, name string, b []byte) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}

	return path
}

func TestEndpointURL(t *testing.T) {
	t.Parallel()

	tests := []struct {
		endpoint string
		insecure bool
		want     string
		wantErr  bool
	}{
		{"collector:4318", false, "https://collector:4318/v1/traces", false},
		{"collector:4318", true, "http://collector:4318/v1/traces", false},
		{"%zz", true, "", true},
		{"user@collector:4318", false, "", true},
	}
	for _, tt := range tests {
		got, err := endpointURL(Config{Endpoint: tt.endpoint, Insecure: tt.insecure}, "/v1/traces")
		if got != tt.want || (err != nil) != tt.wantErr {
			t.Errorf("endpointURL(%q, insecure %v) = %q, %v; want %q, error %v",
				tt.endpoint, tt.insecure, got, err, tt.want, tt.wantErr)
		}
	}
}
