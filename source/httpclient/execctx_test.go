package httpclient_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"go.vipengele.org/commons/execctx"
	"go.vipengele.org/httpclient"
	"go.vipengele.org/resilience"
)

// received is the pair of correlation headers of one request a server received.
type received struct{ id, service string }

// recorder is the handler of a server that records the correlation headers of each request and
// answers with the status script gives for that attempt, 200 when script is nil.
type recorder struct {
	script func(attempt int) int

	mu   sync.Mutex
	seen []received
}

func (r *recorder) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	r.seen = append(r.seen, received{req.Header.Get(execctx.IDHeader), req.Header.Get(execctx.ServiceNameHeader)})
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

	if got := rec.received(); len(got) != 1 || got[0] != (received{id, "billing"}) {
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

	if got[0] != (received{}) {
		t.Errorf("without a node: %v, want no headers", got[0])
	}

	if got[1].id == "" || got[1].service != "" {
		t.Errorf("without a name: %v, want an ID and no service name", got[1])
	}
}

func TestExecutionContextFilterReplacesCallerValues(t *testing.T) {
	t.Parallel()

	rec, server := newRecorder(t, nil)
	ctx, id := namedNode(t, "billing")
	header := http.Header{execctx.IDHeader: {"mine"}, execctx.ServiceNameHeader: {"mine"}}

	sendGet(t, newClient(t), ctx, server.URL, header)

	if got := rec.received(); len(got) != 1 || got[0] != (received{id, "billing"}) {
		t.Errorf("received = %v, want the node's values", got)
	}

	rec2, server2 := newRecorder(t, nil)

	sendGet(t, newClient(t), t.Context(), server2.URL, header)

	if got := rec2.received(); len(got) != 1 || got[0] != (received{"", ""}) {
		t.Errorf("received = %v, want neither header when the context holds no node", got)
	}

	rec3, server3 := newRecorder(t, nil)
	node, done := execctx.Isolated(t.Context())
	t.Cleanup(done)

	sendGet(t, newClient(t), node, server3.URL, header)

	if got := rec3.received(); len(got) != 1 || got[0] != (received{execctx.ID(node), ""}) {
		t.Errorf("received = %v, want the node's ID and no service name", got)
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
		if r != (received{id, "billing"}) {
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

	if got := rec.received(); len(got) != 1 || got[0] != (received{id, "billing"}) {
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

	if got := rec.received(); len(got) != 1 || got[0] != (received{id, "billing"}) {
		t.Errorf("received = %v, want the node's values after a redirect to another authority", got)
	}

	rec2, server := newRecorder(t, nil)
	same := newRedirectingServer(t, func(*http.Request) string { return server.URL + "/target" })

	sendGet(t, newClient(t), ctx, same.URL, nil)

	if got := rec2.received(); len(got) != 1 || got[0] != (received{id, "billing"}) {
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

	if got := rec.received(); len(got) != 1 || got[0] != (received{"own", ""}) {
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
