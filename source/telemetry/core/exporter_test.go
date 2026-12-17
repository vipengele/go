package telemetry

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/sdk/metric/metricdata"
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
				}))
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

		e, err := buildExporters(t.Context(), cfg, newOptions(nil))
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

	e, err := buildExporters(t.Context(), cfg, newOptions(nil))
	if err != nil {
		t.Fatalf("buildExporters() = %v, want nil", err)
	}

	if e != (exporters{}) {
		t.Errorf("buildExporters(none) = %+v, want no exporter", e)
	}
}

func TestBuildExportersRejectsAnUnknownExporter(t *testing.T) {
	t.Parallel()

	cfg := validEnabled()
	cfg.Exporter = "jaeger"

	if _, err := buildExporters(t.Context(), cfg, newOptions(nil)); err == nil {
		t.Error("buildExporters(jaeger) = nil, want an error")
	}
}

func TestStdoutExporterWritesToTheWriter(t *testing.T) {
	t.Parallel()

	cfg := validEnabled()
	cfg.Exporter = ExporterStdout
	cfg.Traces, cfg.Logs = false, false

	var buf bytes.Buffer

	e, err := buildExporters(t.Context(), cfg, newOptions([]Option{WithWriter(&buf)}))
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
		WithWriter(&buf),
		WithWriter(nil),
	})
	in["a"] = "changed"

	if got.headers["a"] != "1" || got.headers["b"] != "2" || len(got.headers) != 2 {
		t.Errorf("headers = %v, want a=1 b=2 copied from the caller's maps", got.headers)
	}

	if got.writer != &buf {
		t.Error("WithWriter(nil) replaced the writer an earlier WithWriter set")
	}
}

func TestBuildExportersReturnsTheErrorOfAFailingSignal(t *testing.T) {
	t.Parallel()

	// "%zz" fails every gRPC constructor; "a b:1" fails the HTTP metric and log constructors after
	// the HTTP trace constructor succeeded.
	tests := []struct {
		name                  string
		exporter              Exporter
		endpoint              string
		traces, metrics, logs bool
		want                  string
	}{
		{"grpc trace", ExporterOTLPGRPC, "%zz", true, false, false, "telemetry: trace exporter: "},
		{"grpc metric", ExporterOTLPGRPC, "%zz", false, true, false, "telemetry: metric exporter: "},
		{"grpc log", ExporterOTLPGRPC, "%zz", false, false, true, "telemetry: log exporter: "},
		{"http metric after trace", ExporterOTLPHTTP, "a b:1", true, true, false, "telemetry: metric exporter: "},
		{"http log after trace", ExporterOTLPHTTP, "a b:1", true, false, true, "telemetry: log exporter: "},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cfg := validEnabled()
			cfg.Exporter = tt.exporter
			cfg.Endpoint = tt.endpoint
			cfg.Insecure = true
			cfg.Traces, cfg.Metrics, cfg.Logs = tt.traces, tt.metrics, tt.logs

			_, err := buildExporters(t.Context(), cfg, newOptions(nil))
			if err == nil || !strings.HasPrefix(err.Error(), tt.want) {
				t.Errorf("buildExporters() = %v, want an error starting %q", err, tt.want)
			}
		})
	}
}
