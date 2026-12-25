package telemetry

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"go.vipengele.org/httpserver"
	telemetry "go.vipengele.org/telemetry/core"
)

// lockedBuffer is the stdout exporter's writer, written from the SDK's goroutines.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return bytes.Clone(b.buf.Bytes())
}

// stdoutSpan is the part of a span the stdout exporter writes that the tests read.
type stdoutSpan struct {
	Name        string
	SpanContext struct{ TraceID string }
	Parent      struct{ TraceID, SpanID string }
	Links       []struct {
		SpanContext struct{ TraceID, SpanID string }
	}
	Status     struct{ Code, Description string }
	Attributes []stdoutAttr
	Events     []struct {
		Name       string
		Attributes []stdoutAttr
	}
}

// stdoutAttr is one attribute as the stdout exporter writes it, an object of its key alone.
type stdoutAttr map[string]any

// attr returns the value of the attribute key in attrs, and whether it is there.
func attr(attrs []stdoutAttr, key string) (any, bool) {
	for _, a := range attrs {
		if v, ok := a[key]; ok {
			return v, true
		}
	}
	return nil, false
}

// recorder is an enabled Telemetry exporting traces to an in-memory stdout exporter.
type recorder struct {
	t   *testing.T
	tel *telemetry.Telemetry
	out *lockedBuffer
}

// newRecorder returns a recorder whose Telemetry is built with coreOpts besides the exporter writer.
func newRecorder(t *testing.T, coreOpts ...telemetry.Option) *recorder {
	t.Helper()
	out := &lockedBuffer{}
	tel, err := telemetry.New(t.Context(), telemetry.Config{
		Enabled:     true,
		ServiceName: "httpserver-telemetry-test",
		Exporter:    telemetry.ExporterStdout,
		SampleRatio: 1,
		Traces:      true,
	}, append([]telemetry.Option{telemetry.WithWriter(out)}, coreOpts...)...)
	if err != nil {
		t.Fatalf("telemetry.New: %v", err)
	}
	return &recorder{t: t, tel: tel, out: out}
}

// spans shuts the Telemetry down and returns the raw export and the spans in it.
func (r *recorder) spans() ([]byte, []stdoutSpan) {
	r.t.Helper()
	if err := r.tel.Shutdown(r.t.Context()); err != nil {
		r.t.Fatalf("Shutdown: %v", err)
	}
	raw := r.out.Bytes()
	var spans []stdoutSpan
	dec := json.NewDecoder(bytes.NewReader(raw))
	for {
		var s stdoutSpan
		if err := dec.Decode(&s); errors.Is(err, io.EOF) {
			return raw, spans
		} else if err != nil {
			r.t.Fatalf("decode stdout exporter output: %v\n%s", err, raw)
		}
		spans = append(spans, s)
	}
}

// onlySpan returns the one span of the export.
func (r *recorder) onlySpan() ([]byte, stdoutSpan) {
	r.t.Helper()
	raw, spans := r.spans()
	if len(spans) != 1 {
		r.t.Fatalf("exported %d spans, want 1:\n%s", len(spans), raw)
	}
	return raw, spans[0]
}

// build returns the server httpserver.Build makes of h.
func build(t *testing.T, h http.Handler) *http.Server {
	t.Helper()
	srv, err := httpserver.New(h).Build(t.Context())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	return srv
}

func serve(srv *http.Server, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	srv.Handler.ServeHTTP(rec, req)
	return rec
}

func TestWrapRecordsAServerSpanWithMethodAndStatusAndNoRequestID(t *testing.T) {
	rec := newRecorder(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /items/{id}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	srv := build(t, mux)
	Wrap(rec.tel, srv)

	resp := serve(srv, httptest.NewRequest(http.MethodGet, "http://localhost/items/7", nil))
	if resp.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.Code)
	}
	requestID := resp.Header().Get("X-Request-Id")
	if requestID == "" {
		t.Fatal("response carries no X-Request-Id")
	}

	raw, s := rec.onlySpan()
	// Build hands the mux a copy of the request, so the pattern the mux sets never reaches the
	// request the wrapper sees.
	if s.Name != http.MethodGet {
		t.Errorf("span name = %q, want %q", s.Name, http.MethodGet)
	}
	if _, ok := attr(s.Attributes, "http.route"); ok {
		t.Errorf("span carries http.route, want none: %+v", s.Attributes)
	}
	if v, _ := attr(s.Attributes, "http.request.method"); v != http.MethodGet {
		t.Errorf("http.request.method = %v, want GET", v)
	}
	if v, _ := attr(s.Attributes, "http.response.status_code"); v != float64(http.StatusOK) {
		t.Errorf("http.response.status_code = %v, want 200", v)
	}
	if s.Status.Code != "Unset" {
		t.Errorf("status = %q, want Unset", s.Status.Code)
	}
	if bytes.Contains(raw, []byte(requestID)) {
		t.Errorf("export holds the request ID %q:\n%s", requestID, raw)
	}
}

func TestWrapRecordsTheHostTheUserAgentAndTheFirstForwardedAddressAndNoOtherHeader(t *testing.T) {
	rec := newRecorder(t)
	srv := build(t, http.NotFoundHandler())
	Wrap(rec.tel, srv)
	req := httptest.NewRequest(http.MethodGet, "http://localhost/", nil)
	req.Host = "attacker.example:8443"
	req.Header.Set("User-Agent", "probe/1")
	req.Header.Set("X-Forwarded-For", "203.0.113.7, 10.0.0.1")
	req.Header.Set("X-Custom", "custom-header-value")

	serve(srv, req)

	raw, s := rec.onlySpan()
	if v, _ := attr(s.Attributes, "user_agent.original"); v != "probe/1" {
		t.Errorf("user_agent.original = %v, want probe/1", v)
	}
	if v, _ := attr(s.Attributes, "server.address"); v != "attacker.example" {
		t.Errorf("server.address = %v, want attacker.example", v)
	}
	if v, _ := attr(s.Attributes, "server.port"); fmt.Sprint(v) != "8443" {
		t.Errorf("server.port = %v, want 8443", v)
	}
	if v, _ := attr(s.Attributes, "client.address"); v != "203.0.113.7" {
		t.Errorf("client.address = %v, want 203.0.113.7", v)
	}
	if bytes.Contains(raw, []byte("custom-header-value")) {
		t.Errorf("export holds the X-Custom header:\n%s", raw)
	}
}

func TestWrapNamesTheSpanByTheRouteTheWrappedMuxSets(t *testing.T) {
	rec := newRecorder(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /items/{id}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	srv := &http.Server{Handler: mux}
	Wrap(rec.tel, srv)

	serve(srv, httptest.NewRequest(http.MethodGet, "http://localhost/items/7", nil))

	_, s := rec.onlySpan()
	if s.Name != "GET /items/{id}" {
		t.Errorf("span name = %q, want %q", s.Name, "GET /items/{id}")
	}
}

func TestWrapServesANilHandlerWithTheDefaultServeMux(t *testing.T) {
	rec := newRecorder(t)
	reached := false
	// DefaultServeMux is global and rejects a pattern registered twice, so each run takes its own.
	path := fmt.Sprintf("/wrap-test-nil-handler-%d", time.Now().UnixNano())
	http.HandleFunc("GET "+path, func(w http.ResponseWriter, _ *http.Request) {
		reached = true
		w.WriteHeader(http.StatusNoContent)
	})
	srv := &http.Server{}
	Wrap(rec.tel, srv)

	resp := serve(srv, httptest.NewRequest(http.MethodGet, "http://localhost"+path, nil))

	if !reached || resp.Code != http.StatusNoContent {
		t.Errorf("reached = %v, status = %d, want the DefaultServeMux handler and 204", reached, resp.Code)
	}
	rec.onlySpan()
}

func TestWrapContinuesTheIncomingTraceContext(t *testing.T) {
	const (
		traceID = "4bf92f3577b34da6a3ce929d0e0e4736"
		spanID  = "00f067aa0ba902b7"
	)
	rec := newRecorder(t)
	srv := build(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	Wrap(rec.tel, srv)

	req := httptest.NewRequest(http.MethodGet, "http://localhost/", nil)
	req.Header.Set("Traceparent", "00-"+traceID+"-"+spanID+"-01")
	serve(srv, req)

	_, s := rec.onlySpan()
	if s.SpanContext.TraceID != traceID || s.Parent.SpanID != spanID {
		t.Errorf("span trace %s parent %s, want trace %s parent %s",
			s.SpanContext.TraceID, s.Parent.SpanID, traceID, spanID)
	}
}

func TestWrapStartsANewRootLinkedToTheIncomingContextOfAPublicEndpoint(t *testing.T) {
	const (
		traceID = "4bf92f3577b34da6a3ce929d0e0e4736"
		spanID  = "00f067aa0ba902b7"
	)
	rec := newRecorder(t)
	srv := build(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	Wrap(rec.tel, srv, WithPublicEndpoint())

	req := httptest.NewRequest(http.MethodGet, "http://localhost/", nil)
	req.Header.Set("Traceparent", "00-"+traceID+"-"+spanID+"-01")
	serve(srv, req)

	_, s := rec.onlySpan()
	if s.SpanContext.TraceID == traceID || s.Parent.SpanID == spanID {
		t.Errorf("span trace %s parent %s continues the incoming context", s.SpanContext.TraceID, s.Parent.SpanID)
	}
	if len(s.Links) != 1 || s.Links[0].SpanContext.TraceID != traceID || s.Links[0].SpanContext.SpanID != spanID {
		t.Errorf("links = %+v, want one to trace %s span %s", s.Links, traceID, spanID)
	}
}

func TestWrapEndsARequestRecoverAnswersWithA500WithTheErrorStatus(t *testing.T) {
	rec := newRecorder(t)
	srv := build(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("handler failed with secret-panic-value")
	}))
	Wrap(rec.tel, srv)

	resp := serve(srv, httptest.NewRequest(http.MethodGet, "http://localhost/", nil))
	if resp.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", resp.Code)
	}

	raw, s := rec.onlySpan()
	if s.Status.Code != "Error" {
		t.Errorf("status = %q, want Error", s.Status.Code)
	}
	if s.Status.Description != "" {
		t.Errorf("status description = %q, want none", s.Status.Description)
	}
	if v, _ := attr(s.Attributes, "http.response.status_code"); v != float64(http.StatusInternalServerError) {
		t.Errorf("http.response.status_code = %v, want 500", v)
	}
	if bytes.Contains(raw, []byte("secret")) {
		t.Errorf("export holds the panic value:\n%s", raw)
	}
}

func TestWrapLeavesTheHandlerOfADisabledTelemetryUnchanged(t *testing.T) {
	disabled, err := telemetry.New(t.Context(), telemetry.Config{})
	if err != nil {
		t.Fatalf("telemetry.New: %v", err)
	}
	for name, tel := range map[string]*telemetry.Telemetry{"disabled": disabled, "nil": nil} {
		t.Run(name, func(t *testing.T) {
			mux := http.NewServeMux()
			srv := &http.Server{Handler: mux}
			Wrap(tel, srv)
			if h, ok := srv.Handler.(*http.ServeMux); !ok || h != mux {
				t.Errorf("Handler = %T, want the server's own mux", srv.Handler)
			}
		})
	}
}

func TestWrapHandsTheHandlerTheRequestAsItArrived(t *testing.T) {
	rec := newRecorder(t)
	var gotURL, gotHost string
	srv := &http.Server{Handler: http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		gotURL, gotHost = r.URL.String(), r.Host
	})}
	Wrap(rec.tel, srv)

	req := httptest.NewRequest(http.MethodGet, "http://user:pw@localhost/path?token=t#frag", nil)
	req.Host = "user:pw@localhost"
	serve(srv, req)
	rec.spans()

	if gotURL != "http://user:pw@localhost/path?token=t#frag" || gotHost != "user:pw@localhost" {
		t.Errorf("handler saw URL %q and Host %q, want the request's own", gotURL, gotHost)
	}
	if !strings.HasPrefix(gotURL, "http://user:pw@") {
		t.Errorf("handler URL %q lost its userinfo", gotURL)
	}
}
