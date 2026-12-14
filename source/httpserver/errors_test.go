package httpserver_test

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"go.vipengele.org/httpserver"
)

// envelopeJSON returns the body the built-in handler writes for code and message, both plain ASCII
// with nothing JSON escapes differently from Go.
func envelopeJSON(code, message string) string {
	return fmt.Sprintf("{\n  \"schema\": 1,\n  \"error\": {\n    \"code\": %q,\n    \"message\": %q\n  }\n}\n", code, message)
}

// assertBuiltIn fails t unless rec is the built-in handler's answer: status and the envelope of
// code and message, with its Content-Type, Content-Length, Cache-Control and nosniff headers.
func assertBuiltIn(t *testing.T, rec *httptest.ResponseRecorder, status int, code, message string) {
	t.Helper()
	body := envelopeJSON(code, message)
	if rec.Code != status || rec.Body.String() != body {
		t.Errorf("got %d %q, want %d %q", rec.Code, rec.Body, status, body)
	}
	for k, v := range map[string]string{
		"Content-Type":           "application/json",
		"Content-Length":         strconv.Itoa(len(body)),
		"Cache-Control":          "no-store",
		"X-Content-Type-Options": "nosniff",
	} {
		if got := rec.Header().Values(k); len(got) != 1 || got[0] != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
}

func TestTheBuiltInHandlerWritesTheEnvelopeAndHeaders(t *testing.T) {
	rec := httptest.NewRecorder()

	httpserver.Reject(rec, httptest.NewRequest(http.MethodGet, "/x", nil), &httpserver.Rejection{
		Status: http.StatusNotFound, Code: "not_found", Message: "no such job",
	})

	want := "{\n  \"schema\": 1,\n  \"error\": {\n    \"code\": \"not_found\",\n    \"message\": \"no such job\"\n  }\n}\n"
	if got := rec.Body.String(); got != want {
		t.Errorf("body = %q, want %q", got, want)
	}
	if got := envelopeJSON("not_found", "no such job"); got != want {
		t.Errorf("envelopeJSON = %q, want %q", got, want)
	}
	if rec.Code != http.StatusNotFound {
		t.Errorf("status = %d, want %d", rec.Code, http.StatusNotFound)
	}
	for k, v := range map[string]string{
		"Content-Type":           "application/json",
		"Cache-Control":          "no-store",
		"X-Content-Type-Options": "nosniff",
	} {
		if got := rec.Header().Get(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
}

func TestPanicErrorNamesTheValueAndUnwrapsAnErrorValue(t *testing.T) {
	cause := errors.New("cause")
	pe := &httpserver.PanicError{Value: cause}
	if got, want := pe.Error(), "httpserver: serve panicked: cause"; got != want {
		t.Errorf("Error = %q, want %q", got, want)
	}
	if !errors.Is(pe, cause) {
		t.Error("PanicError does not unwrap to an error value")
	}
	if got := (&httpserver.PanicError{Value: "boom"}).Unwrap(); got != nil {
		t.Errorf("Unwrap of a non-error value = %v, want nil", got)
	}
}
