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

	"go.vipengele.org/commons/logging"
)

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
	if out := logs.String(); !strings.Contains(out, "http handler panic") || !strings.Contains(out, "request_id=req-1") {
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

	if out := logs.String(); !strings.Contains(out, "request_id=req-1") {
		t.Errorf("log %q lacks request_id=req-1", out)
	}
}

func TestWithRequestIDWithoutAttrsHoldsOnlyTheRequestID(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/x", nil)
	if got := withRequestID(r); len(got) != 0 {
		t.Errorf("withRequestID without an ID = %v, want empty", got)
	}
	r = r.WithContext(context.WithValue(r.Context(), requestIDKey{}, "req-1"))
	got := withRequestID(r)
	if len(got) != 1 || !got[0].(slog.Attr).Equal(slog.String("request_id", "req-1")) {
		t.Errorf("withRequestID = %v, want [request_id=req-1]", got)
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
