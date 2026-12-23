package httpclient_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.vipengele.org/commons/execctx"
	"go.vipengele.org/httpclient"
	"go.vipengele.org/resilience"
)

// received is the values of each execution-context header of one request a server received, nil for
// a header the request did not carry.
type received struct{ correlation, upstream, service []string }

// sent returns what a server receives for a request carrying the Correlation ID correlation, the
// node ID upstream and the service name service, each as exactly one value, or no field at all
// where it is empty.
func sent(correlation, upstream, service string) received {
	values := func(v string) []string {
		if v == "" {
			return nil
		}

		return []string{v}
	}

	return received{values(correlation), values(upstream), values(service)}
}

func (r received) equal(o received) bool {
	return slices.Equal(r.correlation, o.correlation) && slices.Equal(r.upstream, o.upstream) &&
		slices.Equal(r.service, o.service)
}

func (r received) String() string {
	return fmt.Sprintf("{correlation: %q, upstream: %q, service: %q}", r.correlation, r.upstream, r.service)
}

// headersOf returns the execution-context values of h, as received.
func headersOf(h http.Header) received {
	return received{
		h.Values(execctx.CorrelationIDHeader),
		h.Values(execctx.UpstreamIDHeader),
		h.Values(execctx.UpstreamServiceHeader),
	}
}

// recorder is the handler of a server that records the execution-context headers of each request and
// answers with the status script gives for that attempt, 200 when script is nil.
type recorder struct {
	script func(attempt int) int

	mu   sync.Mutex
	seen []received
}

func (r *recorder) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	r.seen = append(r.seen, headersOf(req.Header))
	attempt := len(r.seen)
	r.mu.Unlock()

	status := http.StatusOK
	if r.script != nil {
		status = r.script(attempt)
	}

	w.WriteHeader(status)
}

func (r *recorder) received() []received {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append([]received(nil), r.seen...)
}

func newRecorder(t *testing.T, script func(attempt int) int) (*recorder, *httptest.Server) {
	t.Helper()

	rec := &recorder{script: script}
	server := httptest.NewServer(rec)
	t.Cleanup(server.Close)

	return rec, server
}

func newClient(t *testing.T, opts ...httpclient.Option) *httpclient.Client {
	t.Helper()

	c, err := httpclient.New(opts...)
	if err != nil {
		t.Fatal(err)
	}

	return c
}

func sendGet(t *testing.T, c *httpclient.Client, ctx context.Context, target string, header http.Header) *http.Request {
	t.Helper()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		t.Fatal(err)
	}

	for k, v := range header {
		req.Header[k] = v
	}

	resp, err := c.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	return req
}

// namedNode returns a context holding a unit of work of the service name, and what a server receives
// for a request sent under it.
func namedNode(t *testing.T, name string) (context.Context, received) {
	t.Helper()

	ctx, done := execctx.NewUnitOfWork(t.Context(), execctx.WithServiceName(name))
	t.Cleanup(done)

	return ctx, sent(execctx.CorrelationID(ctx), execctx.ID(ctx), name)
}

func TestExecutionContextFilterSendsTheCorrelationIDAndTheUpstreamNode(t *testing.T) {
	t.Parallel()

	rec, server := newRecorder(t, nil)
	ctx, want := namedNode(t, "billing")

	if len(want.correlation) != 1 || len(want.upstream) != 1 {
		t.Fatalf("the node has no Correlation ID or no ID: %v", want)
	}

	req := sendGet(t, newClient(t), ctx, server.URL, nil)

	if got := rec.received(); len(got) != 1 || !got[0].equal(want) {
		t.Errorf("received = %v, want one request with %v", got, want)
	}

	if len(req.Header) != 0 {
		t.Errorf("the request passed in was modified: %v", req.Header)
	}
}

func TestExecutionContextFilterSendsNothingWithoutANodeOrAName(t *testing.T) {
	t.Parallel()

	rec, server := newRecorder(t, nil)
	c := newClient(t)

	sendGet(t, c, t.Context(), server.URL, nil)

	ctx, done := execctx.Child(t.Context())
	t.Cleanup(done)

	sendGet(t, c, ctx, server.URL, nil)

	got := rec.received()
	if len(got) != 2 {
		t.Fatalf("received %d requests, want 2", len(got))
	}

	if !got[0].equal(sent("", "", "")) {
		t.Errorf("without a node: %v, want no headers", got[0])
	}

	if !got[1].equal(sent("", execctx.ID(ctx), "")) {
		t.Errorf("without a Correlation ID or a name: %v, want only the node's ID", got[1])
	}
}

func TestExecutionContextFilterReplacesCallerValues(t *testing.T) {
	t.Parallel()

	rec, server := newRecorder(t, nil)
	ctx, want := namedNode(t, "billing")
	header := http.Header{
		execctx.CorrelationIDHeader: {"mine"}, execctx.UpstreamIDHeader: {"mine"},
		execctx.UpstreamServiceHeader: {"mine"},
	}

	sendGet(t, newClient(t), ctx, server.URL, header)

	if got := rec.received(); len(got) != 1 || !got[0].equal(want) {
		t.Errorf("received = %v, want the node's values", got)
	}

	rec2, server2 := newRecorder(t, nil)

	sendGet(t, newClient(t), t.Context(), server2.URL, header)

	if got := rec2.received(); len(got) != 1 || !got[0].equal(sent("", "", "")) {
		t.Errorf("received = %v, want no header when the context holds no node", got)
	}

	rec3, server3 := newRecorder(t, nil)
	node, done := execctx.Child(t.Context())
	t.Cleanup(done)

	sendGet(t, newClient(t), node, server3.URL, header)

	if got := rec3.received(); len(got) != 1 || !got[0].equal(sent("", execctx.ID(node), "")) {
		t.Errorf("received = %v, want only the node's ID", got)
	}
}

func TestExecutionContextFilterReplacesCallerValuesUnderEverySpelling(t *testing.T) {
	t.Parallel()

	headers := map[string]http.Header{
		"lowercase keys": {
			"x-correlation-id": {"mine"}, "x-upstream-id": {"mine"}, "x-upstream-service": {"mine"},
		},
		"empty values": {
			execctx.CorrelationIDHeader: {""}, execctx.UpstreamIDHeader: {""},
			execctx.UpstreamServiceHeader: {""},
		},
		"empty then a value": {
			execctx.CorrelationIDHeader: {"", "x"}, execctx.UpstreamIDHeader: {"", "x"},
			execctx.UpstreamServiceHeader: {"", "x"},
		},
		"lowercase and canonical": {
			"x-correlation-id": {"mine"}, execctx.CorrelationIDHeader: {"theirs"},
			"x-upstream-id": {"mine"}, execctx.UpstreamIDHeader: {"theirs"},
			"x-upstream-service": {"mine"}, execctx.UpstreamServiceHeader: {"theirs"},
		},
	}

	for name, header := range headers {
		t.Run(name+"/with a node", func(t *testing.T) {
			t.Parallel()

			rec, server := newRecorder(t, nil)
			ctx, want := namedNode(t, "billing")
			before := header.Clone()

			req := sendGet(t, newClient(t), ctx, server.URL, header)

			if got := rec.received(); len(got) != 1 || !got[0].equal(want) {
				t.Errorf("received = %v, want only the node's values", got)
			}

			if !maps.EqualFunc(req.Header, before, slices.Equal) {
				t.Errorf("the request passed in was modified: %v, want %v", req.Header, before)
			}
		})

		t.Run(name+"/without a node", func(t *testing.T) {
			t.Parallel()

			rec, server := newRecorder(t, nil)
			before := header.Clone()

			req := sendGet(t, newClient(t), t.Context(), server.URL, header)

			if got := rec.received(); len(got) != 1 || !got[0].equal(sent("", "", "")) {
				t.Errorf("received = %v, want no header", got)
			}

			if !maps.EqualFunc(req.Header, before, slices.Equal) {
				t.Errorf("the request passed in was modified: %v, want %v", req.Header, before)
			}
		})
	}
}

func TestExecutionContextFilterSendsNoFieldForAnEmptyRequestHeader(t *testing.T) {
	t.Parallel()

	rec, server := newRecorder(t, nil)

	err := newClient(t).Get(server.URL).
		Header(execctx.CorrelationIDHeader, "").
		Header(execctx.UpstreamIDHeader, "").
		Header(execctx.UpstreamServiceHeader, "").
		Do(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if got := rec.received(); len(got) != 1 || !got[0].equal(sent("", "", "")) {
		t.Errorf("received = %v, want no header without a node", got)
	}
}

func TestExecutionContextFilterSendsTheHeadersOfARequestWithANilHeader(t *testing.T) {
	t.Parallel()

	rec, server := newRecorder(t, nil)
	ctx, want := namedNode(t, "billing")

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}

	req.Header = nil

	resp, err := newClient(t).RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	if got := rec.received(); len(got) != 1 || !got[0].equal(want) {
		t.Errorf("received = %v, want the node's values", got)
	}

	if req.Header != nil {
		t.Errorf("the request passed in was modified: %v", req.Header)
	}
}

// probe returns the Filters that record the request entering the execution-context Filter, in in,
// and the one it passes on, in out.
func probe(in, out **http.Request) []httpclient.Option {
	record := func(name string, order int, into **http.Request) httpclient.Option {
		return httpclient.WithFilter(httpclient.NewFilter(name, order,
			func(next httpclient.Transport) httpclient.Transport {
				return httpclient.TransportFunc(func(req *http.Request) (*http.Response, error) {
					*into = req

					return next.RoundTrip(req)
				})
			}))
	}

	return []httpclient.Option{
		record("probe-in", httpclient.OrderExecutionContext-1, in),
		record("probe-out", httpclient.OrderExecutionContext+1, out),
	}
}

func TestExecutionContextFilterClonesOnlyWhenItHasAHeaderToSetOrRemove(t *testing.T) {
	t.Parallel()

	named := func(t *testing.T) context.Context {
		ctx, _ := namedNode(t, "billing")

		return ctx
	}

	unnamed := func(t *testing.T) context.Context {
		ctx, done := execctx.Child(t.Context())
		t.Cleanup(done)

		return ctx
	}

	none := func(t *testing.T) context.Context { return t.Context() }

	cases := []struct {
		name   string
		ctx    func(t *testing.T) context.Context
		header http.Header
		clone  bool
	}{
		{"no node, no header", none, nil, false},
		{"no node, another header", none, http.Header{"X-Other": {"1"}}, false},
		{"no node, an empty Correlation ID", none, http.Header{execctx.CorrelationIDHeader: {""}}, true},
		{"no node, an empty upstream ID", none, http.Header{execctx.UpstreamIDHeader: {""}}, true},
		{"no node, an empty upstream service", none, http.Header{execctx.UpstreamServiceHeader: {""}}, true},
		{"no node, a lowercase Correlation ID key", none, http.Header{"x-correlation-id": {""}}, true},
		{"no node, a lowercase upstream ID key", none, http.Header{"x-upstream-id": {""}}, true},
		{"no node, a lowercase upstream service key", none, http.Header{"x-upstream-service": {""}}, true},
		{"a node without a name", unnamed, nil, true},
		{"a named node", named, nil, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, server := newRecorder(t, nil)

			var in, out *http.Request

			before := tc.header.Clone()
			sendGet(t, newClient(t, probe(&in, &out)...), tc.ctx(t), server.URL, tc.header)

			if in == nil || out == nil {
				t.Fatal("the probes saw no request")
			}

			if cloned := in != out; cloned != tc.clone {
				t.Errorf("request passed on as a clone = %t, want %t", cloned, tc.clone)
			}

			if !maps.EqualFunc(in.Header, before, slices.Equal) {
				t.Errorf("the request passed in was modified: %v, want %v", in.Header, before)
			}
		})
	}
}

func TestExecutionContextFilterSendsTheSameValuesOnEveryAttempt(t *testing.T) {
	t.Parallel()

	rec, server := newRecorder(t, func(attempt int) int {
		if attempt < 3 {
			return http.StatusServiceUnavailable
		}

		return http.StatusOK
	})

	backoff, err := resilience.FixedBackoff(time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}

	policy, err := resilience.NewRetry("api", resilience.RetryConfig{MaxAttempts: 3, Backoff: backoff})
	if err != nil {
		t.Fatal(err)
	}

	retry, err := httpclient.RetryFilter(policy)
	if err != nil {
		t.Fatal(err)
	}

	ctx, want := namedNode(t, "billing")

	sendGet(t, newClient(t, httpclient.WithFilter(retry)), ctx, server.URL, nil)

	got := rec.received()
	if len(got) != 3 {
		t.Fatalf("received %d attempts, want 3", len(got))
	}

	for i, r := range got {
		if !r.equal(want) {
			t.Errorf("attempt %d = %v, want %v", i+1, r, want)
		}
	}
}

func TestExecutionContextFilterSurvivesWith(t *testing.T) {
	t.Parallel()

	rec, server := newRecorder(t, nil)

	derived, err := newClient(t).With(httpclient.WithHeader("X-Other", "1"))
	if err != nil {
		t.Fatal(err)
	}

	ctx, want := namedNode(t, "billing")

	sendGet(t, derived, ctx, server.URL, nil)

	if got := rec.received(); len(got) != 1 || !got[0].equal(want) {
		t.Errorf("received = %v, want the node's values", got)
	}
}

func TestExecutionContextHeadersFollowRedirects(t *testing.T) {
	t.Parallel()

	rec, target := newRecorder(t, nil)

	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, otherHostURL(t, target, "/target"), http.StatusFound)
	}))
	t.Cleanup(redirector.Close)

	engine := httpclient.NewEngine(httpclient.RedirectPolicy{AllowOtherHosts: true})
	ctx, want := namedNode(t, "billing")

	sendGet(t, newClient(t, httpclient.WithEngine(engine)), ctx, redirector.URL, nil)

	if got := rec.received(); len(got) != 1 || !got[0].equal(want) {
		t.Errorf("received = %v, want the node's values after a redirect to another authority", got)
	}

	rec2, server := newRecorder(t, nil)
	same := newRedirectingServer(t, func(*http.Request) string { return server.URL + "/target" })

	sendGet(t, newClient(t), ctx, same.URL, nil)

	if got := rec2.received(); len(got) != 1 || !got[0].equal(want) {
		t.Errorf("received = %v, want the node's values after a redirect", got)
	}
}

func TestExecutionContextFilterRefusesAConsumerFilterOnItsOrder(t *testing.T) {
	t.Parallel()

	passthrough := httpclient.NewFilter("mine", httpclient.OrderExecutionContext,
		func(next httpclient.Transport) httpclient.Transport { return next })

	_, err := httpclient.New(httpclient.WithFilter(passthrough))

	var dup *httpclient.DuplicateOrderError
	if !errors.As(err, &dup) {
		t.Fatalf("err = %v, want a *DuplicateOrderError", err)
	}
}

func TestExecutionContextFilterIsReplacedByTheSameName(t *testing.T) {
	t.Parallel()

	rec, server := newRecorder(t, nil)

	own := httpclient.NewFilter("execution-context", httpclient.OrderExecutionContext,
		func(next httpclient.Transport) httpclient.Transport {
			return httpclient.TransportFunc(func(req *http.Request) (*http.Response, error) {
				out := req.Clone(req.Context())
				out.Header.Set(execctx.CorrelationIDHeader, "own")

				return next.RoundTrip(out)
			})
		})

	ctx, _ := namedNode(t, "billing")

	sendGet(t, newClient(t, httpclient.WithFilter(own)), ctx, server.URL, nil)

	if got := rec.received(); len(got) != 1 || !got[0].equal(sent("own", "", "")) {
		t.Errorf("received = %v, want only the substitute's header", got)
	}
}

// checksumBody is a request body whose reader sets the trailer X-Checksum on trailer as it reaches
// EOF.
type checksumBody struct {
	data    io.Reader
	trailer http.Header
}

func (b *checksumBody) Read(p []byte) (int, error) {
	n, err := b.data.Read(p)
	if errors.Is(err, io.EOF) {
		b.trailer.Set("X-Checksum", "sum")
	}

	return n, err
}

func TestExecutionContextFilterKeepsTrailerValuesTheBodySetsAtEOF(t *testing.T) {
	t.Parallel()

	var got struct {
		checksum string
		headers  received
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		got.checksum = r.Trailer.Get("X-Checksum")
		got.headers = headersOf(r.Header)
	}))
	t.Cleanup(server.Close)

	ctx, want := namedNode(t, "billing")
	trailer := http.Header{"X-Checksum": nil}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL,
		&checksumBody{data: strings.NewReader("payload"), trailer: trailer})
	if err != nil {
		t.Fatal(err)
	}

	req.ContentLength = -1
	req.Trailer = trailer

	resp, err := newClient(t).RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	if got.checksum != "sum" {
		t.Errorf("trailer X-Checksum received = %q, want %q", got.checksum, "sum")
	}

	if !got.headers.equal(want) {
		t.Errorf("headers received = %v, want %v", got.headers, want)
	}
}
