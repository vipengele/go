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

func TestHandlerDropsTheHeadersTheFailedHandlerSetAndKeepsTheOuterOnes(t *testing.T) {
	logger, _ := testLogger()
	h := httpserver.Handler(func(w http.ResponseWriter, _ *http.Request) error {
		w.Header().Set("Set-Cookie", "session=abc")
		w.Header().Set("Content-Encoding", "gzip")
		return errors.New("boom")
	})
	outer := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Request-Id", "req-1")
		h.ServeHTTP(w, r)
	})
	rec := serveBuilt(t, httpserver.New(outer).Logger(logger))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	for _, name := range []string{"Set-Cookie", "Content-Encoding"} {
		if v := rec.Header().Get(name); v != "" {
			t.Errorf("%s = %q, want it dropped", name, v)
		}
	}
	if got := rec.Header().Get("X-Request-Id"); got != "req-1" {
		t.Errorf("X-Request-Id = %q, want req-1", got)
	}
}

func TestHandlerLogsTheCauseOfA5xxRejectionOnly(t *testing.T) {
	cause := errors.New("upstream refused the connection")
	_, logs := serveHandler(t, func(http.ResponseWriter, *http.Request) error {
		return &httpserver.Rejection{Status: http.StatusServiceUnavailable, Code: "unavailable", Err: cause}
	})
	if !strings.Contains(logs, cause.Error()) || !strings.Contains(logs, "unavailable") {
		t.Errorf("logs = %q, want the cause and the code", logs)
	}

	_, logs = serveHandler(t, func(http.ResponseWriter, *http.Request) error {
		return &httpserver.Rejection{Status: http.StatusBadRequest, Code: "bad_request", Err: cause}
	})
	if strings.Contains(logs, cause.Error()) {
		t.Errorf("logs = %q, want the cause unlogged for a 4xx", logs)
	}
}

func TestHandlerLogsTheCauseByTheRejectionStatusNotTheAnsweredOne(t *testing.T) {
	cause := errors.New("lookup failed")
	tests := []struct {
		name     string
		status   int
		answered int
		logged   bool
	}{
		{"4xx answered as 503", http.StatusBadRequest, http.StatusServiceUnavailable, false},
		{"unset answered as 404", 0, http.StatusNotFound, true},
		{"out of range answered as 404", 600, http.StatusNotFound, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logger, logs := testLogger()
			rec := serveBuilt(t, httpserver.New(httpserver.Handler(func(http.ResponseWriter, *http.Request) error {
				return &httpserver.Rejection{Status: tt.status, Code: "failed", Err: cause}
			})).Logger(logger).ErrorHandler(answering(1, tt.answered, "answered")))
			if rec.Code != tt.answered {
				t.Errorf("status = %d, want %d", rec.Code, tt.answered)
			}
			if got := strings.Contains(logs.String(), "http handler error"); got != tt.logged {
				t.Errorf("logged = %t, want %t; logs = %q", got, tt.logged, logs.String())
			}
			if tt.logged && !strings.Contains(logs.String(), "level=ERROR") && !strings.Contains(logs.String(), `"level":"ERROR"`) {
				t.Errorf("logs = %q, want the Error level", logs.String())
			}
		})
	}
}

func TestHandlerLogsTheCauseOfARejectionWithAnUnanswerableStatus(t *testing.T) {
	cause := errors.New("database offline")
	rec, logs := serveHandler(t, func(http.ResponseWriter, *http.Request) error {
		return &httpserver.Rejection{Code: httpserver.CodeInternal, Message: "failed", Err: cause}
	})
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", rec.Code)
	}
	if !strings.Contains(logs, cause.Error()) {
		t.Errorf("logs = %q, want the cause", logs)
	}
}

func TestHandlerLogsTheCauseOfA5xxRequestError(t *testing.T) {
	rec, logs := serveHandler(t, func(http.ResponseWriter, *http.Request) error {
		return fmt.Errorf("call: %w", &httpserver.RequestError{Status: http.StatusBadGateway, Code: "upstream_failed", Message: "upstream answered garbage"})
	})
	if rec.Code != http.StatusBadGateway {
		t.Errorf("status = %d, want 502", rec.Code)
	}
	if !strings.Contains(logs, "http handler error") || !strings.Contains(logs, "upstream_failed") {
		t.Errorf("logs = %q, want the request error logged with its code", logs)
	}
}

func TestHandlerLogsTheCauseFromStatus500Up(t *testing.T) {
	cause := errors.New("disk full")
	for status, logged := range map[int]bool{499: false, 500: true} {
		_, logs := serveHandler(t, func(http.ResponseWriter, *http.Request) error {
			return &httpserver.Rejection{Status: status, Code: "failed", Err: cause}
		})
		if got := strings.Contains(logs, cause.Error()); got != logged {
			t.Errorf("status %d: logged = %t, want %t; logs = %q", status, got, logged, logs)
		}
	}
}
