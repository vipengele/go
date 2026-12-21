package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"go.opentelemetry.io/otel/baggage"
	"go.vipengele.org/httpclient"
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
	SpanKind    int
	SpanContext struct{ TraceID, SpanID string }
	Status      struct{ Code, Description string }
	Attributes  []stdoutAttr
	Events      []struct {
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

func newRecorder(t *testing.T) *recorder {
	t.Helper()
	out := &lockedBuffer{}
	tel, err := telemetry.New(t.Context(), telemetry.Config{
		Enabled:     true,
		ServiceName: "httpclient-telemetry-test",
		Exporter:    telemetry.ExporterStdout,
		SampleRatio: 1,
		Traces:      true,
	}, telemetry.WithWriter(out))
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

// filter returns the Filter of the recorder's Telemetry built with opts.
func (r *recorder) filter(opts ...Option) httpclient.Filter {
	r.t.Helper()
	f, ok := Filter(r.tel, opts...)
	if !ok || f == nil {
		r.t.Fatalf("Filter = %v, %v, want a Filter", f, ok)
	}
	return f
}

// chain returns the Transport that sends through filters and then the default Engine.
func chain(t *testing.T, filters ...httpclient.Filter) httpclient.Transport {
	t.Helper()
	tr, err := httpclient.NewChain(httpclient.NewEngine(httpclient.RedirectPolicy{}), filters...)
	if err != nil {
		t.Fatalf("NewChain: %v", err)
	}
	return tr
}

// send sends a GET of rawURL through tr, closing the response body, and returns the error.
func send(t *testing.T, tr httpclient.Transport, rawURL string) error {
	t.Helper()
	return sendContext(t.Context(), t, tr, rawURL)
}

// sendContext is send with the request context ctx.
func sendContext(ctx context.Context, t *testing.T, tr httpclient.Transport, rawURL string) error {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	resp, err := tr.RoundTrip(req)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	return nil
}

// headerServer is a test server answering each request with the next of statuses, the last one
// repeated, and keeping the traceparent and the baggage header each request carries.
type headerServer struct {
	*httptest.Server
	mu           sync.Mutex
	traceparents []string
	baggage      []string
	urls         []string
}

func newHeaderServer(t *testing.T, statuses ...int) *headerServer {
	t.Helper()
	s := &headerServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		n := len(s.traceparents)
		s.traceparents = append(s.traceparents, r.Header.Get("Traceparent"))
		s.baggage = append(s.baggage, r.Header.Get("Baggage"))
		s.urls = append(s.urls, r.URL.String())
		s.mu.Unlock()
		w.WriteHeader(statuses[min(n, len(statuses)-1)])
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *headerServer) received() ([]string, []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.traceparents...), append([]string(nil), s.urls...)
}

func TestFilterRecordsAClientSpanAndSendsItsTraceparent(t *testing.T) {
	rec := newRecorder(t)
	srv := newHeaderServer(t, http.StatusOK)

	f := rec.filter()
	if f.Name() != FilterName || f.Order() != httpclient.OrderObservability {
		t.Errorf("Filter %q at %d, want %q at %d", f.Name(), f.Order(), FilterName, httpclient.OrderObservability)
	}

	if err := send(t, chain(t, f), srv.URL+"/items/7"); err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}

	_, s := rec.onlySpan()
	if s.Name != http.MethodGet {
		t.Errorf("span name = %q, want %q", s.Name, http.MethodGet)
	}
	// trace.SpanKindClient
	if s.SpanKind != 3 {
		t.Errorf("span kind = %d, want 3 (client)", s.SpanKind)
	}
	if v, _ := attr(s.Attributes, "http.response.status_code"); v != float64(http.StatusOK) {
		t.Errorf("http.response.status_code = %v, want 200", v)
	}
	traceparents, _ := srv.received()
	want := "00-" + s.SpanContext.TraceID + "-" + s.SpanContext.SpanID + "-01"
	if len(traceparents) != 1 || traceparents[0] != want {
		t.Errorf("server received traceparent %q, want %q", traceparents, want)
	}
}

// retryUntilNil is a retry policy calling op until it returns nil, at most attempts times, with no
// wait between the calls.
type retryUntilNil struct{ attempts int }

func (retryUntilNil) Name() string { return "api" }

func (p retryUntilNil) Do(ctx context.Context, op func(context.Context) error) error {
	var err error
	for range p.attempts {
		if err = op(ctx); err == nil {
			return nil
		}
	}
	return err
}

// baggageContext returns the test's context carrying the baggage member tenant=t1.
func baggageContext(t *testing.T) context.Context {
	t.Helper()
	m, err := baggage.NewMember("tenant", "t1")
	if err != nil {
		t.Fatalf("baggage.NewMember: %v", err)
	}
	b, err := baggage.New(m)
	if err != nil {
		t.Fatalf("baggage.New: %v", err)
	}
	return baggage.ContextWithBaggage(t.Context(), b)
}

func TestFilterPropagatesBaggageOnlyWithWithBaggage(t *testing.T) {
	for name, tc := range map[string]struct {
		opts        []Option
		wantBaggage string
	}{
		"default":      {wantBaggage: ""},
		"with baggage": {opts: []Option{WithBaggage()}, wantBaggage: "tenant=t1"},
	} {
		t.Run(name, func(t *testing.T) {
			rec := newRecorder(t)
			srv := newHeaderServer(t, http.StatusOK)

			if err := sendContext(baggageContext(t), t, chain(t, rec.filter(tc.opts...)), srv.URL+"/"); err != nil {
				t.Fatalf("RoundTrip: %v", err)
			}

			_, s := rec.onlySpan()
			traceparents, _ := srv.received()
			want := "00-" + s.SpanContext.TraceID + "-" + s.SpanContext.SpanID + "-01"
			if len(traceparents) != 1 || traceparents[0] != want {
				t.Errorf("server received traceparent %q, want %q", traceparents, want)
			}
			srv.mu.Lock()
			got := append([]string(nil), srv.baggage...)
			srv.mu.Unlock()
			if len(got) != 1 || got[0] != tc.wantBaggage {
				t.Errorf("server received baggage %q, want %q", got, tc.wantBaggage)
			}
		})
	}
}

func TestFilterRecordsOneSpanForARetriedRequest(t *testing.T) {
	rec := newRecorder(t)
	srv := newHeaderServer(t, http.StatusServiceUnavailable, http.StatusOK)

	retry, err := httpclient.RetryFilter(retryUntilNil{attempts: 3})
	if err != nil {
		t.Fatalf("RetryFilter: %v", err)
	}

	if err := send(t, chain(t, retry, rec.filter()), srv.URL+"/"); err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}

	_, s := rec.onlySpan()
	if v, _ := attr(s.Attributes, "http.response.status_code"); v != float64(http.StatusOK) {
		t.Errorf("http.response.status_code = %v, want 200", v)
	}
	traceparents, _ := srv.received()
	want := "00-" + s.SpanContext.TraceID + "-" + s.SpanContext.SpanID + "-01"
	if len(traceparents) != 2 || traceparents[0] != want || traceparents[1] != want {
		t.Errorf("server received traceparents %q, want two of %q", traceparents, want)
	}
}

func TestFilterReturnsNoFilterForADisabledTelemetry(t *testing.T) {
	disabled, err := telemetry.New(t.Context(), telemetry.Config{})
	if err != nil {
		t.Fatalf("telemetry.New: %v", err)
	}
	for name, tel := range map[string]*telemetry.Telemetry{"disabled": disabled, "nil": nil} {
		t.Run(name, func(t *testing.T) {
			if f, ok := Filter(tel); ok || f != nil {
				t.Errorf("Filter = %v, %v, want nil, false", f, ok)
			}
		})
	}
}

func TestFilterSendsTheRequestURLAsTheCallerGaveIt(t *testing.T) {
	rec := newRecorder(t)
	srv := newHeaderServer(t, http.StatusOK)

	if err := send(t, chain(t, rec.filter()), srv.URL+"/path?token=t&x=1"); err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	rec.spans()

	_, urls := srv.received()
	if len(urls) != 1 || !strings.HasSuffix(urls[0], "/path?token=t&x=1") {
		t.Errorf("server received %q, want the request's own path and query", urls)
	}
}

func TestFilterSendsTheCallersTrailerMap(t *testing.T) {
	rec := newRecorder(t)

	var sent http.Header
	terminal := httpclient.TransportFunc(func(req *http.Request) (*http.Response, error) {
		sent = req.Trailer
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: req}, nil
	})
	tr, err := httpclient.NewChain(terminal, rec.filter())
	if err != nil {
		t.Fatalf("NewChain: %v", err)
	}

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://example.test/upload", strings.NewReader("x"))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Trailer = http.Header{"X-Checksum": nil}
	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	_ = resp.Body.Close()

	// A body sets trailer values on the map the Transport sent, at EOF.
	sent.Set("X-Checksum", "abc")
	if got := req.Trailer.Get("X-Checksum"); got != "abc" {
		t.Errorf("caller's Trailer X-Checksum = %q, want %q: the Transport was sent a copy of the map", got, "abc")
	}
}
