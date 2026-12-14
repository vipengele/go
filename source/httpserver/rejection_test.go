package httpserver_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.vipengele.org/httpserver"
)

func TestRejectOutsideAServerAnswersWithTheBuiltIn(t *testing.T) {
	rec := httptest.NewRecorder()
	rej := notFound()
	httpserver.Reject(rec, httptest.NewRequest(http.MethodGet, "/x", nil), &rej)

	assertBuiltIn(t, rec, http.StatusNotFound, "not_found", "no such job")
}

func TestRejectReplacesTheBodyHeadersOnTheWriter(t *testing.T) {
	rec := httptest.NewRecorder()
	rec.Header().Set("Content-Type", "text/html")
	rec.Header().Set("Content-Length", "9999")
	rec.Header().Set("X-Request-Id", "abc")
	rej := notFound()
	httpserver.Reject(rec, httptest.NewRequest(http.MethodGet, "/x", nil), &rej)

	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", got)
	}
	if got := rec.Header().Get("Content-Length"); got == "9999" {
		t.Errorf("Content-Length = %q, want the body's", got)
	}
	if got := rec.Header().Get("X-Request-Id"); got != "abc" {
		t.Errorf("X-Request-Id = %q, want abc", got)
	}
}

func TestRejectAnswersAnInvalidRejectionStatusWith500(t *testing.T) {
	rec := httptest.NewRecorder()
	httpserver.Reject(rec, httptest.NewRequest(http.MethodGet, "/x", nil), &httpserver.Rejection{Code: httpserver.CodeInternal})
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", rec.Code)
	}
}

func TestRejectOfNilIsAnInternalError(t *testing.T) {
	rec := httptest.NewRecorder()
	httpserver.Reject(rec, httptest.NewRequest(http.MethodGet, "/x", nil), nil)
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), `"internal_error"`) {
		t.Errorf("got %d %q, want 500 internal_error", rec.Code, rec.Body)
	}
}

func TestRejectionIsAnErrorWrappingItsCause(t *testing.T) {
	cause := errors.New("cause")
	var err error = &httpserver.Rejection{Status: http.StatusBadRequest, Code: httpserver.CodeBadRequest, Message: "bad", Err: cause}

	if !errors.Is(err, cause) {
		t.Error("errors.Is(rejection, cause) = false, want true")
	}
	if got, want := err.Error(), "400 bad_request: bad: cause"; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
}

func TestRejectClearsTheWritersBodyHeadersWhenTheAnswerHasNoBody(t *testing.T) {
	h := testHandler{handle: func(_ *http.Request, _ *httpserver.Rejection, resp *httpserver.Response) {
		resp.Status(http.StatusGone)
		resp.Header().Set("Content-Length", "42")
		resp.Header().Set("Transfer-Encoding", "chunked")
	}}
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Content-Length", "9999")
		w.Header().Set("Transfer-Encoding", "chunked")
		rej := notFound()
		httpserver.Reject(w, r, &rej)
	})
	rec := serveBuilt(t, httpserver.New(next).ErrorHandler(h))

	if rec.Code != http.StatusGone || rec.Body.Len() != 0 {
		t.Errorf("got %d %q, want 410 and no body", rec.Code, rec.Body)
	}
	for _, k := range []string{"Content-Type", "Content-Length", "Transfer-Encoding"} {
		if got := rec.Header().Values(k); len(got) != 0 {
			t.Errorf("%s = %q, want none", k, got)
		}
	}
}

func TestRejectWithholdsTheRequiredHeadersFromA3xxOnly(t *testing.T) {
	rej := httpserver.Rejection{
		Status: http.StatusUnauthorized, Code: httpserver.CodeUnauthenticated,
		Header: http.Header{"Www-Authenticate": {"Bearer"}},
	}
	for status, required := range map[int]bool{200: true, 299: true, 300: false, 399: false, 400: true} {
		rec := serveBuilt(t, httpserver.New(rejecting(rej)).ErrorHandler(answering(0, status, "body")))

		if rec.Code != status {
			t.Errorf("%d: status = %d", status, rec.Code)
		}
		if got := rec.Header().Get("WWW-Authenticate") == "Bearer"; got != required {
			t.Errorf("%d: WWW-Authenticate set = %t, want %t", status, got, required)
		}
	}
}

func TestRejectAcceptsEveryFinalStatusFrom200To599(t *testing.T) {
	for _, status := range []int{200, 599} {
		logger, logs := testLogger()
		rec := serveBuilt(t, httpserver.New(rejecting(notFound())).Logger(logger).
			ErrorHandler(answering(0, status, "body")))

		if rec.Code != status {
			t.Errorf("%d: status = %d, want it answered as set", status, rec.Code)
		}
		if strings.Contains(logs.String(), "invalid status") {
			t.Errorf("%d: log %q reports a valid status as invalid", status, logs)
		}
	}
}
