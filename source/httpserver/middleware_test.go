package httpserver_test

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.vipengele.org/commons/logging"
	"go.vipengele.org/httpserver"
)

func okHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(handlerRan))
	})
}

const handlerRan = "handler ran"

func assertEnvelope(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if rec.Code != status {
		t.Errorf("status = %d, want %d", rec.Code, status)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", got)
	}
	if body := rec.Body.String(); !strings.Contains(body, `"code": "`+code+`"`) {
		t.Errorf("body %q lacks the code %q", body, code)
	}
}

func newLogger() (*logging.Logger, *bytes.Buffer) {
	var buf bytes.Buffer
	return logging.Wrap(slog.NewTextHandler(&buf, nil), logging.HandlerOptions{}), &buf
}

func TestRecoverAnswers500BeforeAnythingIsWritten(t *testing.T) {
	logger, logs := newLogger()
	h := httpserver.Recover(logger)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("X-Partial", "1")
		panic("boom")
	}))
	rec := httptest.NewRecorder()

	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x/../jobs?q=1", nil))

	assertEnvelope(t, rec, http.StatusInternalServerError, "internal_error")
	if got := rec.Header().Get("X-Partial"); got != "" {
		t.Errorf("X-Partial = %q, want the handler's headers dropped", got)
	}
	out := logs.String()
	for _, want := range []string{"level=ERROR", "boom", "method=GET", "path=/jobs", "stack="} {
		if !strings.Contains(out, want) {
			t.Errorf("log %q lacks %q", out, want)
		}
	}
}

func TestRecoverKeepsTheRequestIDAndRejectsThroughTheChain(t *testing.T) {
	var got *httpserver.Rejection
	answering := testHandler{handle: func(_ *http.Request, rej *httpserver.Rejection, resp *httpserver.Response) {
		got = rej
		resp.Body("text/plain", []byte("answered"))
	}}
	inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Partial", "1")
		panic("boom")
	})
	rec := serveBuilt(t, httpserver.New(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Request-Id", "abc")
		inner.ServeHTTP(w, r)
	})).Logger(logging.Discard()).ErrorHandler(answering))

	if rec.Code != http.StatusInternalServerError || rec.Body.String() != "answered" {
		t.Errorf("got %d %q, want 500 from the handler", rec.Code, rec.Body)
	}
	if got == nil || got.Code != httpserver.CodeInternal || got.Err == nil || !strings.Contains(got.Err.Error(), "boom") {
		t.Errorf("rejection = %+v, want CodeInternal with the panic as its cause", got)
	}
	if v := rec.Header().Get("X-Request-Id"); v != "abc" {
		t.Errorf("X-Request-Id = %q, want abc", v)
	}
	if v := rec.Header().Get("X-Partial"); v != "" {
		t.Errorf("X-Partial = %q, want the handler's headers dropped", v)
	}
}

func TestRecoverAbortsAResponseAlreadyStarted(t *testing.T) {
	for name, start := range map[string]func(http.ResponseWriter){
		"after WriteHeader": func(w http.ResponseWriter) { w.WriteHeader(http.StatusAccepted) },
		"after Write":       func(w http.ResponseWriter) { _, _ = w.Write([]byte("partial")) },
		"after Flush":       func(w http.ResponseWriter) { _ = http.NewResponseController(w).Flush() },
	} {
		t.Run(name, func(t *testing.T) {
			logger, logs := newLogger()
			h := httpserver.Recover(logger)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				start(w)
				panic("boom")
			}))
			rec := httptest.NewRecorder()

			got := recoverServe(h, rec, httptest.NewRequest(http.MethodGet, "/", nil))

			if got != http.ErrAbortHandler {
				t.Fatalf("panic = %v, want http.ErrAbortHandler", got)
			}
			if strings.Contains(rec.Body.String(), "internal_error") {
				t.Errorf("body %q carries an envelope after the response started", rec.Body.String())
			}
			if !strings.Contains(logs.String(), "boom") {
				t.Errorf("log %q lacks the panic value", logs.String())
			}
		})
	}
}

func TestRecoverAbortsAfterAFinalStatusWithoutABody(t *testing.T) {
	h := httpserver.Recover(logging.Discard())(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		panic("boom")
	}))
	rec := httptest.NewRecorder()

	if got := recoverServe(h, rec, httptest.NewRequest(http.MethodGet, "/", nil)); got != http.ErrAbortHandler {
		t.Fatalf("panic = %v, want http.ErrAbortHandler", got)
	}
	if strings.Contains(rec.Body.String(), "internal_error") {
		t.Errorf("body %q carries an envelope after the response started", rec.Body.String())
	}
}

func TestRecoverAnswersAfterAnInformationalStatus(t *testing.T) {
	h := httpserver.Recover(logging.Discard())(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusEarlyHints)
		panic("boom")
	}))
	rec := httptest.NewRecorder()

	if got := recoverServe(h, rec, httptest.NewRequest(http.MethodGet, "/", nil)); got != nil {
		t.Fatalf("panic = %v, want none", got)
	}
	if !strings.Contains(rec.Body.String(), "internal_error") {
		t.Errorf("body %q lacks the internal_error envelope", rec.Body.String())
	}
}

func TestRecoverRepanicsErrAbortHandlerUnchanged(t *testing.T) {
	logger, logs := newLogger()
	h := httpserver.Recover(logger)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic(http.ErrAbortHandler)
	}))
	rec := httptest.NewRecorder()

	got := recoverServe(h, rec, httptest.NewRequest(http.MethodGet, "/", nil))

	if got != http.ErrAbortHandler {
		t.Fatalf("panic = %v, want http.ErrAbortHandler", got)
	}
	if rec.Body.Len() != 0 {
		t.Errorf("body = %q, want empty", rec.Body.String())
	}
	if logs.Len() != 0 {
		t.Errorf("log = %q, want nothing logged", logs.String())
	}
}

func TestRecoverPassesARequestThatDoesNotPanic(t *testing.T) {
	rec := httptest.NewRecorder()
	httpserver.Recover(nil)(okHandler()).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want %d", rec.Code, http.StatusOK)
	}
}

func recoverServe(h http.Handler, w http.ResponseWriter, r *http.Request) (v any) {
	defer func() { v = recover() }()
	h.ServeHTTP(w, r)
	return nil
}

func TestLogRecordsMethodPathQueryStatusAndDuration(t *testing.T) {
	logger, logs := newLogger()
	h := httpserver.Log(logger)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	req := httptest.NewRequest(http.MethodPost, "/x/../jobs?page=2", nil)
	req.Header.Set("Authorization", "Bearer "+secret)

	h.ServeHTTP(httptest.NewRecorder(), req)

	out := logs.String()
	for _, want := range []string{"level=INFO", "method=POST", "path=/jobs ", `query="page=2"`, "status=418", "duration="} {
		if !strings.Contains(out, want) {
			t.Errorf("log %q lacks %q", out, want)
		}
	}
	for _, leak := range []string{secret, "Authorization"} {
		if strings.Contains(out, leak) {
			t.Errorf("log %q contains %q", out, leak)
		}
	}
	if n := strings.Count(out, "\n"); n != 1 {
		t.Errorf("log has %d lines, want 1", n)
	}
}

func TestLogStatusDefaultsTo200(t *testing.T) {
	for name, h := range map[string]http.HandlerFunc{
		"nothing written": func(http.ResponseWriter, *http.Request) {},
		"body only":       func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("x")) },
		"informational first": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusEarlyHints)
		},
	} {
		t.Run(name, func(t *testing.T) {
			logger, logs := newLogger()
			httpserver.Log(logger)(h).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
			if !strings.Contains(logs.String(), "status=200") {
				t.Errorf("log %q lacks status=200", logs.String())
			}
			if strings.Contains(logs.String(), "query") {
				t.Errorf("log %q has a query for a URL without one", logs.String())
			}
		})
	}
}

func TestLogStatusSurvivesAFlush(t *testing.T) {
	for name, tt := range map[string]struct {
		status int
		want   string
	}{
		"flush after WriteHeader": {status: http.StatusNotFound, want: "status=404"},
		"flush only":              {status: 0, want: "status=200"},
	} {
		t.Run(name, func(t *testing.T) {
			logger, logs := newLogger()
			h := httpserver.Log(logger)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tt.status != 0 {
					w.WriteHeader(tt.status)
				}
				_ = http.NewResponseController(w).Flush()
			}))

			h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))

			if !strings.Contains(logs.String(), tt.want) {
				t.Errorf("log %q lacks %q", logs.String(), tt.want)
			}
		})
	}
}

func TestResponseControllerFlushesThroughTheWrappers(t *testing.T) {
	for name, mw := range map[string]func(http.Handler) http.Handler{
		"Log":     httpserver.Log(logging.Discard()),
		"Recover": httpserver.Recover(logging.Discard()),
	} {
		t.Run(name, func(t *testing.T) {
			var flushErr error
			h := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				flushErr = http.NewResponseController(w).Flush()
			}))
			rec := httptest.NewRecorder()

			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

			if flushErr != nil {
				t.Errorf("Flush() = %v, want nil", flushErr)
			}
			if !rec.Flushed {
				t.Error("recorder was not flushed")
			}
		})
	}
}

func TestSecureHeadersSetsHeadersOnEveryResponse(t *testing.T) {
	var seen http.Header
	h := httpserver.SecureHeaders("no-store")(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		seen = w.Header().Clone()
		w.WriteHeader(http.StatusOK)
	}))
	rec := httptest.NewRecorder()

	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	for k, v := range map[string]string{"Cache-Control": "no-store", "X-Content-Type-Options": "nosniff"} {
		if got := rec.Header().Get(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
		if got := seen.Get(k); got != v {
			t.Errorf("%s seen by the handler = %q, want %q", k, got, v)
		}
	}
}

func TestSecureHeadersCacheControl(t *testing.T) {
	for name, tc := range map[string]struct {
		value string
		want  string
	}{
		"custom": {value: "private, max-age=60", want: "private, max-age=60"},
		"empty":  {value: "", want: ""},
	} {
		t.Run(name, func(t *testing.T) {
			var seen string
			h := httpserver.SecureHeaders(tc.value)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				seen = w.Header().Get("Cache-Control")
			}))
			rec := httptest.NewRecorder()

			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

			if seen != tc.want || rec.Header().Get("Cache-Control") != tc.want {
				t.Errorf("Cache-Control = %q (handler saw %q), want %q", rec.Header().Get("Cache-Control"), seen, tc.want)
			}
		})
	}
}

func TestAllowHosts(t *testing.T) {
	tests := []struct {
		host string
		ok   bool
	}{
		{host: "localhost", ok: true},
		{host: "localhost:8080", ok: true},
		{host: "LocalHost:1", ok: true},
		{host: "127.0.0.1", ok: true},
		{host: "127.0.0.1:8080", ok: true},
		{host: "192.168.1.20:9", ok: true},
		{host: "[::1]", ok: true},
		{host: "[::1]:8080", ok: true},
		{host: "[2001:db8::1]:443", ok: true},
		{host: "api.example.com", ok: true},
		{host: "api.example.com:9000", ok: true},
		{host: "API.Example.COM:9000", ok: true},
		{host: "pinned.example.com:8443", ok: true},
		{host: "PINNED.example.com:8443", ok: true},
		{host: "pinned.example.com:8080", ok: false},
		{host: "pinned.example.com", ok: false},
		{host: "evil.example.com", ok: false},
		{host: "evil.example.com:8080", ok: false},
		{host: "localhost.evil.com", ok: false},
		{host: "", ok: false},
		{host: "::1", ok: false},
		{host: "[::1", ok: false},
		{host: "[::1]x", ok: false},
		{host: "[127.0.0.1]", ok: false},
		{host: "[localhost]", ok: false},
		{host: "localhost:abc", ok: false},
	}
	h := httpserver.AllowHosts("api.example.com", "Pinned.Example.com:8443", "", "bad:")(okHandler())
	for _, tt := range tests {
		t.Run(tt.host, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.Host = tt.host
			rec := httptest.NewRecorder()

			h.ServeHTTP(rec, req)

			if tt.ok {
				if rec.Code != http.StatusOK {
					t.Errorf("status = %d, want %d", rec.Code, http.StatusOK)
				}
				if rec.Body.String() != handlerRan {
					t.Errorf("body = %q, want the handler's %q", rec.Body.String(), handlerRan)
				}
				return
			}
			assertEnvelope(t, rec, http.StatusMisdirectedRequest, "misdirected_request")
		})
	}
}

func TestAllowHostsRejectsEmptyHostAndEmptyEntry(t *testing.T) {
	h := httpserver.AllowHosts("")(okHandler())
	for _, host := range []string{"", ":80"} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Host = host
		rec := httptest.NewRecorder()

		h.ServeHTTP(rec, req)

		assertEnvelope(t, rec, http.StatusMisdirectedRequest, "misdirected_request")
	}
}

func TestAllowOrigins(t *testing.T) {
	tests := []struct {
		name    string
		origins []string
		ok      bool
	}{
		{name: "no Origin passes", origins: nil, ok: true},
		{name: "listed origin", origins: []string{"https://app.example.com"}, ok: true},
		{name: "listed origin with port", origins: []string{"http://localhost:3000"}, ok: true},
		{name: "scheme and host compare case-insensitively", origins: []string{"HTTPS://App.Example.com"}, ok: true},
		{name: "unlisted origin", origins: []string{"https://evil.example.com"}, ok: false},
		{name: "other scheme", origins: []string{"http://app.example.com"}, ok: false},
		{name: "other port", origins: []string{"http://localhost:3001"}, ok: false},
		{name: "explicit default port is a different origin", origins: []string{"https://app.example.com:443"}, ok: false},
		{name: "null is never allowed", origins: []string{"null"}, ok: false},
		{name: "null is never allowed in any case", origins: []string{"NULL"}, ok: false},
		{name: "several Origin headers", origins: []string{"https://app.example.com", "https://app.example.com"}, ok: false},
	}
	h := httpserver.AllowOrigins("https://app.example.com", "http://localhost:3000", "null", "Null")(okHandler())
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			for _, o := range tt.origins {
				req.Header.Add("Origin", o)
			}
			rec := httptest.NewRecorder()

			h.ServeHTTP(rec, req)

			for k := range rec.Header() {
				if strings.HasPrefix(k, "Access-Control-") {
					t.Errorf("response carries the CORS header %s", k)
				}
			}
			if tt.ok {
				if rec.Code != http.StatusOK {
					t.Errorf("status = %d, want %d", rec.Code, http.StatusOK)
				}
				if rec.Body.String() != handlerRan {
					t.Errorf("body = %q, want the handler's %q", rec.Body.String(), handlerRan)
				}
				return
			}
			assertEnvelope(t, rec, http.StatusForbidden, "forbidden_origin")
		})
	}
}

func TestLimitBody(t *testing.T) {
	tests := []struct {
		name string
		body string
		ok   bool
	}{
		{name: "body within the limit is read whole", body: "12345", ok: true},
		{name: "body over the limit fails with MaxBytesError", body: "123456", ok: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var (
				got     []byte
				readErr error
			)
			h := httpserver.LimitBody(5)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				got, readErr = io.ReadAll(r.Body)
			}))

			h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tt.body)))

			if tt.ok {
				if readErr != nil || string(got) != tt.body {
					t.Errorf("ReadAll() = %q, %v, want %q, nil", got, readErr, tt.body)
				}
				return
			}
			var maxErr *http.MaxBytesError
			if !errors.As(readErr, &maxErr) || maxErr.Limit != 5 {
				t.Errorf("ReadAll() error = %v, want *http.MaxBytesError with limit 5", readErr)
			}
		})
	}
}

func TestLimitBodyOversizeJSONIsAnswered413(t *testing.T) {
	var decodeErr error
	h := httpserver.LimitBody(8)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		var v map[string]string
		decodeErr = httpserver.DecodeJSON(r, &v)
	}))
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"name":"too long for the limit"}`))
	req.Header.Set("Content-Type", "application/json")

	h.ServeHTTP(httptest.NewRecorder(), req)

	var reqErr *httpserver.RequestError
	if !errors.As(decodeErr, &reqErr) || reqErr.Status != http.StatusRequestEntityTooLarge {
		t.Errorf("DecodeJSON() = %v, want a 413 *RequestError", decodeErr)
	}
}

// setDefaultLogger makes slog.Default() write to the returned buffer until the test ends.
func setDefaultLogger(t *testing.T) *bytes.Buffer {
	t.Helper()
	prev := slog.Default()
	var buf bytes.Buffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

func TestLogWithANilLoggerLogsToTheDefaultLogger(t *testing.T) {
	logs := setDefaultLogger(t)

	httpserver.Log(nil)(okHandler()).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/x", nil))

	if out := logs.String(); !strings.Contains(out, "http request") || !strings.Contains(out, "path=/x") {
		t.Errorf("default log = %q, want the request line", out)
	}
}

func TestRecoverWithANilLoggerLogsToTheDefaultLogger(t *testing.T) {
	logs := setDefaultLogger(t)
	boom := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") })

	rec := httptest.NewRecorder()
	httpserver.Recover(nil)(boom).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	if out := logs.String(); !strings.Contains(out, "http handler panic") {
		t.Errorf("default log = %q, want the panic line", out)
	}
	assertEnvelope(t, rec, http.StatusInternalServerError, "internal_error")
}

func TestMiddlewareWritersExposeTheUnderlyingWriter(t *testing.T) {
	tests := map[string]func(http.Handler) http.Handler{
		"Recover": httpserver.Recover(nil),
		"Log":     httpserver.Log(logging.Discard()),
	}
	for name, mw := range tests {
		t.Run(name, func(t *testing.T) {
			var unwrapped http.ResponseWriter
			rec := httptest.NewRecorder()
			h := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				u, ok := w.(interface{ Unwrap() http.ResponseWriter })
				if !ok {
					t.Error("writer has no Unwrap method")
					return
				}
				unwrapped = u.Unwrap()
			}))

			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

			if unwrapped != http.ResponseWriter(rec) {
				t.Errorf("Unwrap() = %v, want the underlying recorder", unwrapped)
			}
		})
	}
}

func TestMiddlewareWritersLetTheControllerReachTheConnection(t *testing.T) {
	tests := map[string]func(http.Handler) http.Handler{
		"Recover": httpserver.Recover(logging.Discard()),
		"Log":     httpserver.Log(logging.Discard()),
	}
	for name, mw := range tests {
		t.Run(name, func(t *testing.T) {
			deadline := make(chan error, 1)
			srv := httptest.NewServer(mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				deadline <- http.NewResponseController(w).SetWriteDeadline(time.Now().Add(time.Minute))
			})))
			t.Cleanup(srv.Close)

			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, nil)
			if err != nil {
				t.Fatalf("NewRequest: %v", err)
			}
			resp, err := srv.Client().Do(req)
			if err != nil {
				t.Fatalf("Do: %v", err)
			}
			_ = resp.Body.Close()

			if deadlineErr := <-deadline; deadlineErr != nil {
				t.Errorf("SetWriteDeadline() = %v, want nil", deadlineErr)
			}
		})
	}
}

func TestRecoverTreatsAHijackedResponseAsSent(t *testing.T) {
	const raw = "HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok"
	logs := make(chanWriter, 1)
	srv := httptest.NewServer(httpserver.Recover(logging.Wrap(slog.NewTextHandler(logs, nil), logging.HandlerOptions{}))(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Errorf("Hijack() = %v, want nil", err)
			return
		}
		_, _ = rw.WriteString(raw)
		_ = rw.Flush()
		_ = conn.Close()
		panic("after hijack")
	})))
	t.Cleanup(srv.Close)

	var d net.Dialer
	conn, err := d.DialContext(t.Context(), "tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_, _ = io.WriteString(conn, "GET / HTTP/1.1\r\nHost: localhost\r\n\r\n")
	got, _ := io.ReadAll(bufio.NewReader(conn))

	if string(got) != raw {
		t.Errorf("connection carried %q, want only the hijacked response", got)
	}
	select {
	case out := <-logs:
		if !strings.Contains(out, "after hijack") {
			t.Errorf("log = %q, want the panic value", out)
		}
	case <-time.After(5 * time.Second):
		t.Error("the panic was not logged")
	}
}

// chanWriter delivers each Write to the channel, so a test can wait for a log line written by a
// server goroutine.
type chanWriter chan string

func (w chanWriter) Write(p []byte) (int, error) {
	w <- string(p)
	return len(p), nil
}

func TestRecoverAddsNoRequestIDWhenNoneWasSet(t *testing.T) {
	rec := httptest.NewRecorder()
	httpserver.Recover(logging.Discard())(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("boom")
	})).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))

	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", rec.Code)
	}
	if v, ok := rec.Header()["X-Request-Id"]; ok {
		t.Errorf("X-Request-Id = %q, want no such key", v)
	}
}

// fetch serves h on an httptest server, over HTTP/2 when http2 is set, and returns the response to one
// GET of / and its body.
func fetch(t *testing.T, h http.Handler, http2 bool) (*http.Response, string) {
	t.Helper()
	srv := httptest.NewUnstartedServer(h)
	srv.Config.ErrorLog = slog.NewLogLogger(slog.DiscardHandler, slog.LevelError)
	if http2 {
		srv.EnableHTTP2 = true
		srv.StartTLS()
	} else {
		srv.Start()
	}
	defer srv.Close()
	r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	resp, err := srv.Client().Do(r)
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read the body: %v", err)
	}
	if http2 != (resp.ProtoMajor == 2) {
		t.Fatalf("protocol = %s, want HTTP/2 to be %t", resp.Proto, http2)
	}
	return resp, string(body)
}

// flushScript is a writer whose next flushes return errs in turn; a nil one flushes.
type flushScript struct {
	http.ResponseWriter
	errs []error
}

func (w *flushScript) FlushError() error {
	err := w.errs[0]
	w.errs = w.errs[1:]
	if err != nil {
		return err
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func TestAFailedHijackLeavesTheResponseToBeAnswered(t *testing.T) {
	// The connection of an HTTP/2 request cannot be hijacked.
	hijack := func(w http.ResponseWriter) error {
		_, _, err := http.NewResponseController(w).Hijack()
		if !errors.Is(err, http.ErrNotSupported) {
			t.Errorf("Hijack() = %v, want http.ErrNotSupported", err)
		}
		return err
	}
	for name, tt := range map[string]struct {
		handler   http.Handler
		status    int
		code      string
		challenge string
	}{
		"Handler": {
			handler: httpserver.Handler(func(w http.ResponseWriter, _ *http.Request) error {
				return &httpserver.Rejection{Status: http.StatusNotImplemented, Code: "no_upgrade", Message: "no upgrade", Err: hijack(w)}
			}),
			status: http.StatusNotImplemented,
			code:   "no_upgrade",
		},
		"Recover": {
			handler: httpserver.Recover(logging.Discard())(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				panic(hijack(w))
			})),
			status: http.StatusInternalServerError,
			code:   "internal_error",
		},
		"RequireAuth": {
			handler: httpserver.RequireAuth(responding(func(w http.ResponseWriter, _ *http.Request, _ error) bool {
				return hijack(w) == nil
			}))(okHandler()),
			status:    http.StatusUnauthorized,
			code:      "unauthorized",
			challenge: "Bearer",
		},
	} {
		t.Run(name, func(t *testing.T) {
			resp, body := fetch(t, tt.handler, true)

			if resp.StatusCode != tt.status || !strings.Contains(body, `"code": "`+tt.code+`"`) {
				t.Errorf("got %d %q, want %d with the code %q", resp.StatusCode, body, tt.status, tt.code)
			}
			if got := resp.Header.Get("WWW-Authenticate"); got != tt.challenge {
				t.Errorf("WWW-Authenticate = %q, want %q", got, tt.challenge)
			}
		})
	}
}

func TestAnUnsupportedFlushLeavesTheResponseToBeAnswered(t *testing.T) {
	logger, logs := newLogger()
	h := httpserver.Log(logger)(httpserver.Handler(func(w http.ResponseWriter, _ *http.Request) error {
		err := http.NewResponseController(w).Flush()
		if !errors.Is(err, http.ErrNotSupported) {
			t.Errorf("Flush() = %v, want http.ErrNotSupported", err)
		}
		return err
	}))

	// The writer http.TimeoutHandler passes on supports no flush.
	resp, body := fetch(t, http.TimeoutHandler(h, time.Minute, ""), false)

	if resp.StatusCode != http.StatusInternalServerError || !strings.Contains(body, "internal_error") {
		t.Errorf("got %d %q, want the 500 envelope", resp.StatusCode, body)
	}
	if !strings.Contains(logs.String(), "status=500") {
		t.Errorf("log %q lacks status=500", logs)
	}
}

func TestAnInvalidStatusLeavesTheResponseToBeAnswered(t *testing.T) {
	logger, logs := newLogger()
	h := httpserver.Log(logger)(httpserver.Recover(logging.Discard())(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(1000)
	})))

	resp, body := fetch(t, h, false)

	if resp.StatusCode != http.StatusInternalServerError || !strings.Contains(body, "internal_error") {
		t.Errorf("got %d %q, want the 500 envelope", resp.StatusCode, body)
	}
	if !strings.Contains(logs.String(), "status=500") {
		t.Errorf("log %q lacks status=500", logs)
	}
}

// begunFlush is the error of a writer that sent the status before the writer below it refused the flush.
type begunFlush struct{ error }

func (e begunFlush) Unwrap() error     { return e.error }
func (begunFlush) ResponseBegun() bool { return true }

func TestAFlushThatMayHaveSentBytesBeginsTheResponse(t *testing.T) {
	for name, errs := range map[string][]error{
		"flushed":                               {nil},
		"flushed, then an unsupported flush":    {nil, http.ErrNotSupported},
		"failed":                                {errors.New("broken pipe")},
		"failed, then an unsupported flush":     {errors.New("broken pipe"), http.ErrNotSupported},
		"unsupported, once the status was sent": {begunFlush{http.ErrNotSupported}},
	} {
		t.Run(name, func(t *testing.T) {
			h := httpserver.Handler(func(w http.ResponseWriter, _ *http.Request) error {
				for _, want := range errs {
					if err := http.NewResponseController(w).Flush(); !errors.Is(err, want) {
						t.Errorf("Flush() = %v, want %v", err, want)
					}
				}
				return errors.New("stream broke")
			})

			resp, body := fetch(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				h.ServeHTTP(&flushScript{ResponseWriter: w, errs: errs}, r)
			}), false)

			if resp.StatusCode != http.StatusOK || body != "" {
				t.Errorf("got %d %q, want the 200 the flush began and no error", resp.StatusCode, body)
			}
		})
	}
}

func TestLogKeepsTheStatusAFlushBegan(t *testing.T) {
	for name, errs := range map[string][]error{
		"flushed, then an unsupported flush": {nil, http.ErrNotSupported},
		"failed":                             {errors.New("broken pipe")},
	} {
		t.Run(name, func(t *testing.T) {
			logger, logs := newLogger()
			h := httpserver.Log(logger)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				for range errs {
					_ = http.NewResponseController(w).Flush()
				}
				w.WriteHeader(http.StatusNotFound)
			}))

			fetch(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				h.ServeHTTP(&flushScript{ResponseWriter: w, errs: errs}, r)
			}), false)

			if !strings.Contains(logs.String(), "status=200") {
				t.Errorf("log %q lacks status=200", logs)
			}
		})
	}
}

func TestAHijackBeginsTheResponseThoughASecondOneFails(t *testing.T) {
	recovered := make(chan any, 1)
	h := httpserver.Recover(logging.Discard())(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Errorf("Hijack() = %v, want nil", err)
			return
		}
		_, _ = rw.WriteString("HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok")
		_ = rw.Flush()
		_ = conn.Close()
		if _, _, err := http.NewResponseController(w).Hijack(); !errors.Is(err, http.ErrHijacked) {
			t.Errorf("second Hijack() = %v, want http.ErrHijacked", err)
		}
		panic("after hijack")
	}))

	_, body := fetch(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		recovered <- recoverServe(h, w, r)
	}), false)

	if body != "ok" {
		t.Errorf("body = %q, want only the hijacked response", body)
	}
	if got := <-recovered; got != http.ErrAbortHandler {
		t.Errorf("panic = %v, want http.ErrAbortHandler", got)
	}
}
