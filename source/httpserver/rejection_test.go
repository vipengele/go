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
	want := httptest.NewRecorder()
	httpserver.Error(want, http.StatusNotFound, "not_found", "no such job")

	rec := httptest.NewRecorder()
	rej := notFound()
	httpserver.Reject(rec, httptest.NewRequest(http.MethodGet, "/x", nil), &rej)

	if rec.Code != want.Code || rec.Body.String() != want.Body.String() {
		t.Errorf("got %d %q, want %d %q", rec.Code, rec.Body, want.Code, want.Body)
	}
	for k, v := range want.Header() {
		if got := rec.Header().Values(k); strings.Join(got, ",") != strings.Join(v, ",") {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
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
