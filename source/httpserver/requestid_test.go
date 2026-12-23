package httpserver

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"go.vipengele.org/commons/execctx"
	"go.vipengele.org/commons/logging"
)

// countRequestIDReq1 counts the whole-token occurrences of the attribute request_id=req-1,
// so a longer value such as req-10 does not count and adjacent duplicates each do.
func countRequestIDReq1(s string) int {
	n := 0
	for _, f := range strings.Fields(s) {
		if f == "request_id=req-1" {
			n++
		}
	}
	return n
}

func TestRequestIDKeepsAWellFormedInboundID(t *testing.T) {
	for _, id := range []string{"a", "z", "A", "Z", "0", "9", "req-1", "A.b_C-9", strings.Repeat("x", 128)} {
		t.Run(id, func(t *testing.T) {
			var inContext, inHeader string
			rec := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodGet, "/x", nil)
			r.Header.Set("X-Request-Id", id)
			requestID()(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				inContext, inHeader = RequestID(r.Context()), r.Header.Get("X-Request-Id")
			})).ServeHTTP(rec, r)

			if got := rec.Header().Get("X-Request-Id"); got != id {
				t.Errorf("response X-Request-Id = %q, want %q", got, id)
			}
			if inContext != id || inHeader != id {
				t.Errorf("context %q, request header %q, want %q", inContext, inHeader, id)
			}
		})
	}
}

func TestRequestIDReplacesAMalformedInboundID(t *testing.T) {
	generated := regexp.MustCompile(`^[0-9a-f]{32}$`)
	for name, values := range map[string][]string{
		"absent":          nil,
		"empty":           {""},
		"too long":        {strings.Repeat("x", 129)},
		"space":           {"a b"},
		"newline":         {"a\nb"},
		"non-ascii":       {"réq"},
		"slash":           {"a/b"},
		"backtick":        {"`"},
		"left brace":      {"{"},
		"at sign":         {"@"},
		"left bracket":    {"["},
		"lone slash":      {"/"},
		"colon":           {":"},
		"multiple values": {"a", "b"},
	} {
		t.Run(name, func(t *testing.T) {
			var inContext, inHeader string
			rec := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodGet, "/x", nil)
			r.Header["X-Request-Id"] = values
			requestID()(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				inContext, inHeader = RequestID(r.Context()), r.Header.Get("X-Request-Id")
			})).ServeHTTP(rec, r)

			got := rec.Header().Values("X-Request-Id")
			if len(got) != 1 || !generated.MatchString(got[0]) {
				t.Fatalf("response X-Request-Id = %q, want 32 hex digits", got)
			}
			if inContext != got[0] || inHeader != got[0] {
				t.Errorf("context %q, request header %q, want %q", inContext, inHeader, got[0])
			}
		})
	}
}

func TestRequestIDGeneratesADifferentIDPerRequest(t *testing.T) {
	h := requestID()(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	ids := map[string]bool{}
	for range 10 {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
		ids[rec.Header().Get("X-Request-Id")] = true
	}
	if len(ids) != 10 {
		t.Errorf("got %d distinct IDs over 10 requests", len(ids))
	}
}

func TestRequestIDIsEmptyOutsideTheMiddleware(t *testing.T) {
	if got := RequestID(httptest.NewRequest(http.MethodGet, "/x", nil).Context()); got != "" {
		t.Errorf("RequestID = %q, want empty", got)
	}
}

func TestRequestIDReachesThePanicLogAndThe500(t *testing.T) {
	var logs bytes.Buffer
	logger := logging.Wrap(slog.NewTextHandler(&logs, nil), logging.HandlerOptions{})
	h := requestID()(Recover(logger)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Partial", "1")
		panic("boom")
	})))
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/x", nil)
	r.Header.Set("X-Request-Id", "req-1")
	h.ServeHTTP(rec, r)

	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", rec.Code)
	}
	if got := rec.Header().Get("X-Request-Id"); got != "req-1" {
		t.Errorf("X-Request-Id = %q, want req-1", got)
	}
	if out := logs.String(); !strings.Contains(out, "http handler panic") || countRequestIDReq1(out) != 1 {
		t.Errorf("log %q lacks the panic record with request_id=req-1", out)
	}
}

func TestRequestIDReachesTheRequestLog(t *testing.T) {
	var logs bytes.Buffer
	logger := logging.Wrap(slog.NewTextHandler(&logs, nil), logging.HandlerOptions{})
	h := requestID()(Log(logger)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})))
	r := httptest.NewRequest(http.MethodGet, "/x", nil)
	r.Header.Set("X-Request-Id", "req-1")
	h.ServeHTTP(httptest.NewRecorder(), r)

	if out := logs.String(); countRequestIDReq1(out) != 1 {
		t.Errorf("log %q does not carry request_id=req-1 exactly once", out)
	}
}

func TestLogOmitsTheRequestIDWhenTheContextHasNone(t *testing.T) {
	var logs bytes.Buffer
	logger := logging.Wrap(slog.NewTextHandler(&logs, nil), logging.HandlerOptions{})
	Log(logger)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).
		ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/x", nil))

	if out := logs.String(); strings.Contains(out, "request_id") {
		t.Errorf("log %q carries request_id", out)
	}
}

// chainOf returns the IDs from the root to the node ctx holds.
func chainOf(ctx context.Context) string {
	for _, a := range execctx.Attrs(ctx) {
		if a.Key == "execution_context" {
			for _, g := range a.Value.Group() {
				if g.Key == "chain" {
					return g.Value.String()
				}
			}
		}
	}
	return ""
}

func serveWith(t *testing.T, header http.Header, h http.HandlerFunc) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/x", nil)
	for k, v := range header {
		r.Header[k] = v
	}
	requestID()(h).ServeHTTP(rec, r)
	return rec
}

// observed is what a handler reads of the request's execution context, "" for what it lacks.
type observed struct{ correlationID, node, chain, upstreamID, upstreamService string }

func observe(ctx context.Context) observed {
	o := observed{correlationID: execctx.CorrelationID(ctx), node: execctx.ID(ctx), chain: chainOf(ctx)}
	o.upstreamID, _ = upstreamIDKey().Get(ctx)
	o.upstreamService, _ = UpstreamServiceKey().Get(ctx)
	return o
}

func TestRequestIDReadsEachExecutionContextHeaderIndependently(t *testing.T) {
	for name, tc := range map[string]struct {
		header                             http.Header
		correlationID, upstreamID, service string
	}{
		"none":             {},
		"all":              {http.Header{"X-Correlation-Id": {"op-1"}, "X-Upstream-Id": {"node-1"}, "X-Upstream-Service": {"billing"}}, "op-1", "node-1", "billing"},
		"correlation only": {http.Header{"X-Correlation-Id": {"op-1"}}, "op-1", "", ""},
		"upstream only":    {http.Header{"X-Upstream-Id": {"node-1"}}, "", "node-1", ""},
		"service only":     {http.Header{"X-Upstream-Service": {"billing"}}, "", "", "billing"},
		"empty":            {http.Header{"X-Correlation-Id": {""}, "X-Upstream-Id": {""}, "X-Upstream-Service": {""}}, "", "", ""},
		"malformed":        {http.Header{"X-Correlation-Id": {"a b"}, "X-Upstream-Id": {"a,b"}, "X-Upstream-Service": {"bad name"}}, "", "", ""},
		"too long":         {http.Header{"X-Correlation-Id": {strings.Repeat("x", 129)}, "X-Upstream-Id": {strings.Repeat("x", 129)}, "X-Upstream-Service": {strings.Repeat("x", 65)}}, "", "", ""},
		"repeated":         {http.Header{"X-Correlation-Id": {"a", "b"}, "X-Upstream-Id": {"a", "b"}, "X-Upstream-Service": {"a", "b"}}, "", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			var got observed
			rec := serveWith(t, tc.header, func(_ http.ResponseWriter, r *http.Request) { got = observe(r.Context()) })

			if rec.Code != http.StatusOK {
				t.Errorf("status = %d, want 200", rec.Code)
			}
			if tc.correlationID != "" && got.correlationID != tc.correlationID {
				t.Errorf("Correlation ID = %q, want %q", got.correlationID, tc.correlationID)
			}
			if tc.correlationID == "" && !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(got.correlationID) {
				t.Errorf("Correlation ID = %q, want a new one", got.correlationID)
			}
			if got.upstreamID != tc.upstreamID || got.upstreamService != tc.service {
				t.Errorf("upstream_id %q, upstream_service %q, want %q and %q", got.upstreamID, got.upstreamService, tc.upstreamID, tc.service)
			}
			chain := got.node
			if tc.upstreamID != "" {
				chain = tc.upstreamID + "," + got.node
			}
			if got.node == "" || got.chain != chain {
				t.Errorf("chain = %q, want %q", got.chain, chain)
			}
		})
	}
}

func TestRequestsUnderOneBaseContextEachStartACorrelationID(t *testing.T) {
	base, done := execctx.NewUnitOfWork(t.Context())
	defer done()
	seen := make(chan observed, 2)
	srv, err := New(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		seen <- observe(r.Context())
	})).Addr("127.0.0.1:0").Build(base)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	running, err := Start(base, srv)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = running.Stop(context.Background()) }()

	ids := map[string]bool{execctx.CorrelationID(base): true}
	for range 2 {
		resp, err := http.Get("http://" + running.Addr().String())
		if err != nil {
			t.Fatalf("GET: %v", err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, want 200", resp.StatusCode)
		}
		got := <-seen
		if got.correlationID == "" || ids[got.correlationID] {
			t.Errorf("Correlation ID = %q, want one that neither the base context nor another request holds", got.correlationID)
		}
		ids[got.correlationID] = true
		if want := execctx.ID(base) + "," + got.node; got.chain != want {
			t.Errorf("chain = %q, want %q: the request is a child of the base context", got.chain, want)
		}
	}
}

// TestOneCorrelationIDFollowsARequestThroughThreeServices sets the headers a service sends with
// net/http, as httpclient does from the context, since httpserver does not require httpclient.
func TestOneCorrelationIDFollowsARequestThroughThreeServices(t *testing.T) {
	var a, b, c observed
	// service starts a server named name that records what it observes and then calls next, if any.
	service := func(name string, got *observed, next string) string {
		srv := httptest.NewUnstartedServer(requestID()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := r.Context()
			*got = observe(ctx)
			if next == "" {
				return
			}
			out, err := http.NewRequestWithContext(ctx, http.MethodGet, next, nil)
			if err != nil {
				t.Errorf("%s: NewRequest: %v", name, err)
				return
			}
			out.Header.Set(execctx.CorrelationIDHeader, execctx.CorrelationID(ctx))
			out.Header.Set(execctx.UpstreamIDHeader, execctx.ID(ctx))
			out.Header.Set(execctx.UpstreamServiceHeader, execctx.ServiceName(ctx))
			resp, err := http.DefaultClient.Do(out)
			if err != nil {
				t.Errorf("%s: call: %v", name, err)
				return
			}
			_ = resp.Body.Close()
		})))
		base, done := execctx.Child(context.Background(), execctx.WithServiceName(name))
		t.Cleanup(done)
		srv.Config.BaseContext = func(net.Listener) context.Context { return base }
		srv.Start()
		t.Cleanup(srv.Close)
		return srv.URL
	}
	urlC := service("c", &c, "")
	urlB := service("b", &b, urlC)
	urlA := service("a", &a, urlB)

	resp, err := http.Get(urlA)
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	_ = resp.Body.Close()

	if a.correlationID == "" || b.correlationID != a.correlationID || c.correlationID != a.correlationID {
		t.Errorf("Correlation IDs = %q, %q, %q, want one shared by all", a.correlationID, b.correlationID, c.correlationID)
	}
	if a.upstreamID != "" || a.upstreamService != "" {
		t.Errorf("a's upstream = %q %q, want none", a.upstreamID, a.upstreamService)
	}
	if b.upstreamID != a.node || b.upstreamService != "a" {
		t.Errorf("b's upstream = %q %q, want %q a", b.upstreamID, b.upstreamService, a.node)
	}
	if c.upstreamID != b.node || c.upstreamService != "b" {
		t.Errorf("c's upstream = %q %q, want %q b", c.upstreamID, c.upstreamService, b.node)
	}
	if want := "," + b.node + "," + c.node; !strings.HasSuffix(c.chain, want) {
		t.Errorf("c's chain = %q, want it to end in %q", c.chain, want)
	}
}

func TestRequestIDClosesTheNodeWhenTheHandlerReturnsOrPanics(t *testing.T) {
	for name, panics := range map[string]bool{"returns": false, "panics": true} {
		t.Run(name, func(t *testing.T) {
			var ctx context.Context
			func() {
				defer func() { _ = recover() }()
				serveWith(t, nil, func(_ http.ResponseWriter, r *http.Request) {
					ctx = r.Context()
					if got, _ := requestIDKey().Get(ctx); got == "" {
						t.Error("handler context holds no request_id property")
					}
					if panics {
						panic("boom")
					}
				})
			}()
			before := RequestID(ctx)
			requestIDKey().Set(ctx, "after")
			if got := RequestID(ctx); got != before {
				t.Errorf("RequestID = %q after the request ended, want %q: node still open", got, before)
			}
		})
	}
}

func TestCountRequestIDReq1CountsWholeTokens(t *testing.T) {
	if got := countRequestIDReq1("a request_id=req-1 request_id=req-1"); got != 2 {
		t.Errorf("adjacent duplicates counted %d, want 2", got)
	}
	if got := countRequestIDReq1("request_id=req-10"); got != 0 {
		t.Errorf("longer value counted %d, want 0", got)
	}
}
