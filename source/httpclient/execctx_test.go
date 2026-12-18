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

// received is the values of each correlation header of one request a server received, nil for a
// header the request did not carry.
type received struct{ id, service []string }

// sent returns what a server receives for a request carrying the ID id and the service name
// service, each as exactly one value, or no field at all where it is empty.
func sent(id, service string) received {
	var r received

	if id != "" {
		r.id = []string{id}
	}

	if service != "" {
		r.service = []string{service}
	}

	return r
}

func (r received) equal(o received) bool {
	return slices.Equal(r.id, o.id) && slices.Equal(r.service, o.service)
}

func (r received) String() string {
	return fmt.Sprintf("{id: %q, service: %q}", r.id, r.service)
}

// recorder is the handler of a server that records the correlation headers of each request and
// answers with the status script gives for that attempt, 200 when script is nil.
type recorder struct {
	script func(attempt int) int

	mu   sync.Mutex
	seen []received
}

func (r *recorder) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	r.seen = append(r.seen, received{req.Header.Values(execctx.IDHeader), req.Header.Values(execctx.ServiceNameHeader)})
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

func namedNode(t *testing.T, name string) (context.Context, string) {
	t.Helper()

	ctx, done := execctx.Isolated(t.Context(), execctx.WithServiceName(name))
	t.Cleanup(done)

	return ctx, execctx.ID(ctx)
}

func TestExecutionContextFilterSendsTheIDAndTheServiceName(t *testing.T) {
	t.Parallel()

	rec, server := newRecorder(t, nil)
	ctx, id := namedNode(t, "billing")

	if id == "" {
		t.Fatal("the node has no ID")
	}

	req := sendGet(t, newClient(t), ctx, server.URL, nil)

	if got := rec.received(); len(got) != 1 || !got[0].equal(sent(id, "billing")) {
		t.Errorf("received = %v, want one request with ID %q and service billing", got, id)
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

	ctx, done := execctx.Entry(t.Context())
	t.Cleanup(done)

	sendGet(t, c, ctx, server.URL, nil)

	got := rec.received()
	if len(got) != 2 {
		t.Fatalf("received %d requests, want 2", len(got))
	}

	if !got[0].equal(sent("", "")) {
		t.Errorf("without a node: %v, want no headers", got[0])
	}

	if len(got[1].id) != 1 || got[1].id[0] == "" || got[1].service != nil {
		t.Errorf("without a name: %v, want an ID and no service name", got[1])
	}
}

func TestExecutionContextFilterReplacesCallerValues(t *testing.T) {
	t.Parallel()

	rec, server := newRecorder(t, nil)
	ctx, id := namedNode(t, "billing")
	header := http.Header{execctx.IDHeader: {"mine"}, execctx.ServiceNameHeader: {"mine"}}

	sendGet(t, newClient(t), ctx, server.URL, header)

	if got := rec.received(); len(got) != 1 || !got[0].equal(sent(id, "billing")) {
		t.Errorf("received = %v, want the node's values", got)
	}

	rec2, server2 := newRecorder(t, nil)

	sendGet(t, newClient(t), t.Context(), server2.URL, header)

	if got := rec2.received(); len(got) != 1 || !got[0].equal(sent("", "")) {
		t.Errorf("received = %v, want neither header when the context holds no node", got)
	}

	rec3, server3 := newRecorder(t, nil)
	node, done := execctx.Isolated(t.Context())
	t.Cleanup(done)

	sendGet(t, newClient(t), node, server3.URL, header)

	if got := rec3.received(); len(got) != 1 || !got[0].equal(sent(execctx.ID(node), "")) {
		t.Errorf("received = %v, want the node's ID and no service name", got)
	}
}

func TestExecutionContextFilterReplacesCallerValuesUnderEverySpelling(t *testing.T) {
	t.Parallel()

	headers := map[string]http.Header{
		"lowercase keys":     {"x-correlation-id": {"mine"}, "x-service-name": {"mine"}},
		"empty values":       {execctx.IDHeader: {""}, execctx.ServiceNameHeader: {""}},
		"empty then a value": {execctx.IDHeader: {"", "x"}, execctx.ServiceNameHeader: {"", "x"}},
		"lowercase and canonical": {
			"x-correlation-id": {"mine"}, execctx.IDHeader: {"theirs"},
			"x-service-name": {"mine"}, execctx.ServiceNameHeader: {"theirs"},
		},
	}

	for name, header := range headers {
		t.Run(name+"/with a node", func(t *testing.T) {
			t.Parallel()

			rec, server := newRecorder(t, nil)
			ctx, id := namedNode(t, "billing")
			before := header.Clone()

			req := sendGet(t, newClient(t), ctx, server.URL, header)

			if got := rec.received(); len(got) != 1 || !got[0].equal(sent(id, "billing")) {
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

			if got := rec.received(); len(got) != 1 || !got[0].equal(sent("", "")) {
				t.Errorf("received = %v, want neither header", got)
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
		Header(execctx.IDHeader, "").
		Header(execctx.ServiceNameHeader, "").
		Do(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if got := rec.received(); len(got) != 1 || !got[0].equal(sent("", "")) {
		t.Errorf("received = %v, want neither header without a node", got)
	}
}

func TestExecutionContextFilterSendsTheHeadersOfARequestWithANilHeader(t *testing.T) {
	t.Parallel()

	rec, server := newRecorder(t, nil)
	ctx, id := namedNode(t, "billing")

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

	if got := rec.received(); len(got) != 1 || !got[0].equal(sent(id, "billing")) {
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
		ctx, done := execctx.Isolated(t.Context())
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
		{"no node, an empty ID", none, http.Header{execctx.IDHeader: {""}}, true},
		{"no node, an empty service name", none, http.Header{execctx.ServiceNameHeader: {""}}, true},
		{"no node, a lowercase ID key", none, http.Header{"x-correlation-id": {""}}, true},
		{"no node, a lowercase service name key", none, http.Header{"x-service-name": {""}}, true},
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

func TestExecutionContextFilterSendsOneIDOnEveryAttempt(t *testing.T) {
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

	ctx, id := namedNode(t, "billing")

	sendGet(t, newClient(t, httpclient.WithFilter(retry)), ctx, server.URL, nil)

	got := rec.received()
	if len(got) != 3 {
		t.Fatalf("received %d attempts, want 3", len(got))
	}

	for i, r := range got {
		if !r.equal(sent(id, "billing")) {
			t.Errorf("attempt %d = %v, want ID %q and service billing", i+1, r, id)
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

	ctx, id := namedNode(t, "billing")

	sendGet(t, derived, ctx, server.URL, nil)

	if got := rec.received(); len(got) != 1 || !got[0].equal(sent(id, "billing")) {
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
	ctx, id := namedNode(t, "billing")

	sendGet(t, newClient(t, httpclient.WithEngine(engine)), ctx, redirector.URL, nil)

	if got := rec.received(); len(got) != 1 || !got[0].equal(sent(id, "billing")) {
		t.Errorf("received = %v, want the node's values after a redirect to another authority", got)
	}

	rec2, server := newRecorder(t, nil)
	same := newRedirectingServer(t, func(*http.Request) string { return server.URL + "/target" })

	sendGet(t, newClient(t), ctx, same.URL, nil)

	if got := rec2.received(); len(got) != 1 || !got[0].equal(sent(id, "billing")) {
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
				out.Header.Set(execctx.IDHeader, "own")

				return next.RoundTrip(out)
			})
		})

	ctx, _ := namedNode(t, "billing")

	sendGet(t, newClient(t, httpclient.WithFilter(own)), ctx, server.URL, nil)

	if got := rec.received(); len(got) != 1 || !got[0].equal(sent("own", "")) {
		t.Errorf("received = %v, want only the substitute's ID", got)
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

	var got struct{ checksum, id, service string }

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		got.checksum = r.Trailer.Get("X-Checksum")
		got.id = r.Header.Get(execctx.IDHeader)
		got.service = r.Header.Get(execctx.ServiceNameHeader)
	}))
	t.Cleanup(server.Close)

	ctx, id := namedNode(t, "billing")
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

	if got.id != id || got.service != "billing" {
		t.Errorf("headers received = %q, %q, want %q, %q", got.id, got.service, id, "billing")
	}
}
