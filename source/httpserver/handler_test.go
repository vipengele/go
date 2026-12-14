package httpserver_test

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.vipengele.org/httpserver"
)

// serveHandler builds a server around httpserver.Handler(fn) and serves it one GET of /x, its
// errors logged to the returned buffer.
func serveHandler(t *testing.T, fn func(http.ResponseWriter, *http.Request) error) (*httptest.ResponseRecorder, string) {
	t.Helper()
	logger, logs := testLogger()
	rec := serveBuilt(t, httpserver.New(httpserver.Handler(fn)).Logger(logger))
	return rec, logs.String()
}

func TestHandlerAnswersAReturnedRejectionAsIs(t *testing.T) {
	rec, _ := serveHandler(t, func(http.ResponseWriter, *http.Request) error {
		rej := notFound()
		return fmt.Errorf("lookup: %w", &rej)
	})

	assertBuiltIn(t, rec, http.StatusNotFound, "not_found", "no such job")
}

func TestHandlerAnswersARequestErrorAsTheRejectionItNames(t *testing.T) {
	rec, _ := serveHandler(t, func(_ http.ResponseWriter, r *http.Request) error {
		var v map[string]string
		return httpserver.DecodeJSON(r, &v) // no Content-Type
	})

	assertBuiltIn(t, rec, http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be application/json")
}

func TestHandlerAnswersAMaxBytesErrorWith413(t *testing.T) {
	rec, _ := serveHandler(t, func(http.ResponseWriter, *http.Request) error {
		return fmt.Errorf("read body: %w", &http.MaxBytesError{Limit: 8})
	})

	assertBuiltIn(t, rec, http.StatusRequestEntityTooLarge, "body_too_large", "request body is too large")
}

func TestHandlerAnswersAnUnknownErrorWithAGeneric500AndLogsIt(t *testing.T) {
	rec, logs := serveHandler(t, func(http.ResponseWriter, *http.Request) error {
		return errors.New("db password rejected")
	})

	assertBuiltIn(t, rec, http.StatusInternalServerError, "internal_error", "internal server error")
	if !strings.Contains(logs, "db password rejected") {
		t.Errorf("logs = %q, want the error text", logs)
	}
}

func TestHandlerLogsAnErrorAfterTheResponseBeganAndWritesNothingMore(t *testing.T) {
	rec, logs := serveHandler(t, func(w http.ResponseWriter, _ *http.Request) error {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte("partial"))
		return errors.New("stream broke")
	})

	if rec.Code != http.StatusAccepted || rec.Body.String() != "partial" {
		t.Errorf("got %d %q, want %d %q", rec.Code, rec.Body.String(), http.StatusAccepted, "partial")
	}
	if !strings.Contains(logs, "stream broke") {
		t.Errorf("logs = %q, want the error text", logs)
	}
}

func TestHandlerWritesNothingForANilError(t *testing.T) {
	rec, _ := serveHandler(t, func(w http.ResponseWriter, _ *http.Request) error {
		w.WriteHeader(http.StatusNoContent)
		return nil
	})

	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Errorf("got %d %q, want %d and no body", rec.Code, rec.Body.String(), http.StatusNoContent)
	}
}
