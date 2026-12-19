package httpserver

import (
	"bytes"
	"context"
	"log/slog"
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

func TestRequestIDStartsTheNodeUnderAValidCorrelationID(t *testing.T) {
	var chain, node string
	serveWith(t, http.Header{"X-Correlation-Id": {"caller-1"}}, func(_ http.ResponseWriter, r *http.Request) {
		chain, node = chainOf(r.Context()), execctx.ID(r.Context())
	})
	if node == "" || chain != "caller-1,"+node {
		t.Errorf("chain = %q, node = %q, want caller-1 then the node", chain, node)
	}
}

func TestRequestIDIgnoresAnInvalidCorrelationID(t *testing.T) {
	for name, values := range map[string][]string{
		"absent":   nil,
		"empty":    {""},
		"space":    {"a b"},
		"too long": {strings.Repeat("x", 300)},
		"repeated": {"a", "b"},
	} {
		t.Run(name, func(t *testing.T) {
			var chain, node string
			rec := serveWith(t, http.Header{"X-Correlation-Id": values}, func(_ http.ResponseWriter, r *http.Request) {
				chain, node = chainOf(r.Context()), execctx.ID(r.Context())
			})
			if node == "" || chain != node {
				t.Errorf("chain = %q, node = %q, want a root node", chain, node)
			}
			if rec.Code != http.StatusOK || rec.Header().Get("X-Correlation-Id") != "" {
				t.Errorf("status %d, X-Correlation-Id %q, want 200 and none", rec.Code, rec.Header().Get("X-Correlation-Id"))
			}
		})
	}
}

func TestRequestIDHoldsTheUpstreamServiceIndependentlyOfTheCorrelationID(t *testing.T) {
	for name, tc := range map[string]struct {
		header http.Header
		want   string
		wantID string
	}{
		"name only":  {http.Header{"X-Service-Name": {"billing"}}, "billing", ""},
		"both":       {http.Header{"X-Service-Name": {"billing"}, "X-Correlation-Id": {"c-1"}}, "billing", "c-1"},
		"id only":    {http.Header{"X-Correlation-Id": {"c-1"}}, "", "c-1"},
		"empty":      {http.Header{"X-Service-Name": {""}}, "", ""},
		"invalid":    {http.Header{"X-Service-Name": {"bad name"}}, "", ""},
		"repeated":   {http.Header{"X-Service-Name": {"a", "b"}}, "", ""},
		"bad id too": {http.Header{"X-Service-Name": {"billing"}, "X-Correlation-Id": {"a b"}}, "billing", ""},
	} {
		t.Run(name, func(t *testing.T) {
			var got, chain, node string
			serveWith(t, tc.header, func(_ http.ResponseWriter, r *http.Request) {
				got, _ = UpstreamServiceKey().Get(r.Context())
				chain, node = chainOf(r.Context()), execctx.ID(r.Context())
			})
			if got != tc.want {
				t.Errorf("upstream_service = %q, want %q", got, tc.want)
			}
			if tc.wantID == "" && chain != node || tc.wantID != "" && chain != tc.wantID+","+node {
				t.Errorf("chain = %q, node = %q, want correlation ID %q", chain, node, tc.wantID)
			}
		})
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
