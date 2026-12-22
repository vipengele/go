package httpserver_test

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.vipengele.org/commons/securityctx"
	"go.vipengele.org/httpserver"
)

const plainHTTPWarning = "exposed over plain HTTP beyond loopback"

func mustBuild(t *testing.T, b *httpserver.Builder) *http.Server {
	t.Helper()
	srv, err := b.Build(context.Background())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	return srv
}

// localRequest returns a request whose Host AllowHosts lets through.
func localRequest(method, target string, body io.Reader) *http.Request {
	r := httptest.NewRequest(method, target, body)
	r.Host = "127.0.0.1"
	return r
}

func TestNewDefaults(t *testing.T) {
	srv := mustBuild(t, httpserver.New(okHandler()).Addr("127.0.0.1:0"))
	if srv.Addr != "127.0.0.1:0" {
		t.Errorf("Addr = %q, want 127.0.0.1:0", srv.Addr)
	}
	for _, c := range []struct {
		name      string
		got, want time.Duration
	}{
		{"ReadHeaderTimeout", srv.ReadHeaderTimeout, 5 * time.Second},
		{"ReadTimeout", srv.ReadTimeout, 30 * time.Second},
		{"WriteTimeout", srv.WriteTimeout, 30 * time.Second},
		{"IdleTimeout", srv.IdleTimeout, 120 * time.Second},
	} {
		if c.got != c.want {
			t.Errorf("%s = %v, want %v", c.name, c.got, c.want)
		}
	}
	if srv.MaxHeaderBytes != 64<<10 {
		t.Errorf("MaxHeaderBytes = %d, want %d", srv.MaxHeaderBytes, 64<<10)
	}
	if srv.TLSConfig != nil {
		t.Errorf("TLSConfig = %v, want nil", srv.TLSConfig)
	}
	if srv.ErrorLog == nil {
		t.Error("ErrorLog is nil, want the logger's")
	}
}

func TestNewLeavesBaseContextNil(t *testing.T) {
	srv := mustBuild(t, httpserver.New(okHandler()))
	if srv.BaseContext != nil {
		t.Error("BaseContext is set, want nil")
	}
}

func TestNewRejectsANilHandler(t *testing.T) {
	srv, err := httpserver.New(nil).Build(context.Background())
	if !errors.Is(err, httpserver.ErrNilHandler) {
		t.Errorf("err = %v, want ErrNilHandler", err)
	}
	if srv != nil {
		t.Errorf("srv = %v, want nil", srv)
	}
}

func TestBuildRejectsInvalidSettings(t *testing.T) {
	for name, set := range map[string]func(*httpserver.Builder) *httpserver.Builder{
		"nil logger":        func(b *httpserver.Builder) *httpserver.Builder { return b.Logger(nil) },
		"nil tls config":    func(b *httpserver.Builder) *httpserver.Builder { return b.TLS(nil) },
		"nil authenticator": func(b *httpserver.Builder) *httpserver.Builder { return b.Authenticator(nil) },
		"nil token func": func(b *httpserver.Builder) *httpserver.Builder {
			return b.BearerTokenFunc(nil, securityctx.User("alice"))
		},
		"negative read header": func(b *httpserver.Builder) *httpserver.Builder {
			return b.Timeouts(httpserver.Timeouts{ReadHeader: -time.Second})
		},
		"negative read": func(b *httpserver.Builder) *httpserver.Builder {
			return b.Timeouts(httpserver.Timeouts{Read: -time.Second})
		},
		"negative write": func(b *httpserver.Builder) *httpserver.Builder {
			return b.Timeouts(httpserver.Timeouts{Write: -time.Second})
		},
		"negative idle": func(b *httpserver.Builder) *httpserver.Builder {
			return b.Timeouts(httpserver.Timeouts{Idle: -time.Second})
		},
		"zero max body bytes":   func(b *httpserver.Builder) *httpserver.Builder { return b.MaxBodyBytes(0) },
		"negative max body len": func(b *httpserver.Builder) *httpserver.Builder { return b.MaxBodyBytes(-1) },
	} {
		t.Run(name, func(t *testing.T) {
			srv, err := set(httpserver.New(okHandler())).Build(context.Background())
			if err == nil {
				t.Fatal("Build succeeded, want an error")
			}
			if srv != nil {
				t.Errorf("srv = %v, want nil", srv)
			}
		})
	}
}

func TestTimeoutsOverridesOnlyNonZeroFields(t *testing.T) {
	srv := mustBuild(t, httpserver.New(okHandler()).Timeouts(httpserver.Timeouts{
		ReadHeader: time.Second,
		Idle:       time.Minute,
	}))

	for _, c := range []struct {
		name      string
		got, want time.Duration
	}{
		{"ReadHeaderTimeout", srv.ReadHeaderTimeout, time.Second},
		{"ReadTimeout", srv.ReadTimeout, httpserver.DefaultReadTimeout},
		{"WriteTimeout", srv.WriteTimeout, httpserver.DefaultWriteTimeout},
		{"IdleTimeout", srv.IdleTimeout, time.Minute},
	} {
		if c.got != c.want {
			t.Errorf("%s = %v, want %v", c.name, c.got, c.want)
		}
	}

	srv = mustBuild(t, httpserver.New(okHandler()).Timeouts(httpserver.Timeouts{
		Read:  2 * time.Second,
		Write: 3 * time.Second,
	}))
	if srv.ReadTimeout != 2*time.Second || srv.WriteTimeout != 3*time.Second {
		t.Errorf("Read, Write = %v, %v, want 2s, 3s", srv.ReadTimeout, srv.WriteTimeout)
	}
	if srv.ReadHeaderTimeout != httpserver.DefaultReadHeaderTimeout || srv.IdleTimeout != httpserver.DefaultIdleTimeout {
		t.Errorf("ReadHeader, Idle = %v, %v, want the defaults", srv.ReadHeaderTimeout, srv.IdleTimeout)
	}
}

func decodeHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var v map[string]string
		if err := httpserver.DecodeJSON(r, &v); err != nil {
			var re *httpserver.RequestError
			if errors.As(err, &re) {
				httpserver.Reject(w, r, &httpserver.Rejection{Status: re.Status, Code: httpserver.Code(re.Code), Message: re.Message})
				return
			}
			httpserver.Reject(w, r, &httpserver.Rejection{
				Status: http.StatusInternalServerError, Code: httpserver.CodeInternal, Message: "internal server error", Err: err,
			})
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

func jsonBody(size int) string {
	return `{"k":"` + strings.Repeat("a", size) + `"}`
}

func postJSON(srv *http.Server, body string) *httptest.ResponseRecorder {
	r := localRequest(http.MethodPost, "/", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.Handler.ServeHTTP(rec, r)
	return rec
}

func TestNewLimitsTheBodyToTheDefault(t *testing.T) {
	srv := mustBuild(t, httpserver.New(decodeHandler()))

	if rec := postJSON(srv, jsonBody(httpserver.DefaultMaxBodyBytes-100)); rec.Code != http.StatusNoContent {
		t.Errorf("body under the limit: status = %d, want 204", rec.Code)
	}
	rec := postJSON(srv, jsonBody(httpserver.DefaultMaxBodyBytes))
	assertEnvelope(t, rec, http.StatusRequestEntityTooLarge, "body_too_large")
}

func TestMaxBodyBytesSetsTheBodyLimit(t *testing.T) {
	srv := mustBuild(t, httpserver.New(decodeHandler()).MaxBodyBytes(64))
	if rec := postJSON(srv, jsonBody(10)); rec.Code != http.StatusNoContent {
		t.Errorf("body under the limit: status = %d, want 204", rec.Code)
	}
	rec := postJSON(srv, jsonBody(100))
	assertEnvelope(t, rec, http.StatusRequestEntityTooLarge, "body_too_large")
}

func TestTLSClonesAndRaisesMinVersion(t *testing.T) {
	cfg := &tls.Config{MinVersion: tls.VersionTLS10, ServerName: "example"} //nolint:gosec // the minimum New raises
	srv := mustBuild(t, httpserver.New(okHandler()).TLS(cfg))
	if srv.TLSConfig == nil {
		t.Fatal("TLSConfig is nil")
	}
	if srv.TLSConfig == cfg {
		t.Error("TLSConfig is the caller's config, want a clone")
	}
	if srv.TLSConfig.MinVersion != tls.VersionTLS12 {
		t.Errorf("MinVersion = %#x, want TLS 1.2", srv.TLSConfig.MinVersion)
	}
	if srv.TLSConfig.ServerName != "example" {
		t.Errorf("ServerName = %q, want the caller's", srv.TLSConfig.ServerName)
	}
	if cfg.MinVersion != tls.VersionTLS10 {
		t.Errorf("caller's MinVersion = %#x, want it unchanged", cfg.MinVersion)
	}
}

func TestTLSRaisesAnUnsetMinVersion(t *testing.T) {
	srv := mustBuild(t, httpserver.New(okHandler()).TLS(&tls.Config{})) //nolint:gosec // the minimum New raises
	if srv.TLSConfig.MinVersion != tls.VersionTLS12 {
		t.Errorf("MinVersion = %#x, want TLS 1.2", srv.TLSConfig.MinVersion)
	}
}

func TestTLSKeepsAHigherMinVersion(t *testing.T) {
	cfg := &tls.Config{MinVersion: tls.VersionTLS13}
	srv := mustBuild(t, httpserver.New(okHandler()).TLS(cfg))
	if srv.TLSConfig.MinVersion != tls.VersionTLS13 {
		t.Errorf("MinVersion = %#x, want TLS 1.3", srv.TLSConfig.MinVersion)
	}
}

func TestNewWarnsAboutPlainHTTPBeyondLoopback(t *testing.T) {
	for _, addr := range []string{"", ":8080", "0.0.0.0:8080", "[::]:8080", "192.168.1.10:8080", "example.com:8080"} {
		t.Run(addr, func(t *testing.T) {
			logger, logs := newLogger()
			mustBuild(t, httpserver.New(okHandler()).Logger(logger).Addr(addr))

			out := logs.String()
			if !strings.Contains(out, "level=WARN") || !strings.Contains(out, plainHTTPWarning) {
				t.Errorf("log %q lacks the plain HTTP warning", out)
			}
			if !strings.Contains(out, "addr="+addr) {
				t.Errorf("log %q does not name the address %q", out, addr)
			}
		})
	}
}

func TestNewIsSilentOnLoopbackOrTLS(t *testing.T) {
	for name, set := range map[string]func(*httpserver.Builder) *httpserver.Builder{
		"127.0.0.1": func(b *httpserver.Builder) *httpserver.Builder { return b.Addr("127.0.0.1:8080") },
		"127.0.0.2": func(b *httpserver.Builder) *httpserver.Builder { return b.Addr("127.0.0.2:8080") },
		"::1":       func(b *httpserver.Builder) *httpserver.Builder { return b.Addr("[::1]:8080") },
		"localhost": func(b *httpserver.Builder) *httpserver.Builder { return b.Addr("localhost:8080") },
		"LocalHost": func(b *httpserver.Builder) *httpserver.Builder { return b.Addr("LocalHost:8080") },
		"tls on 0.0.0.0": func(b *httpserver.Builder) *httpserver.Builder {
			return b.Addr("0.0.0.0:8443").TLS(&tls.Config{MinVersion: tls.VersionTLS12})
		},
		"tls on empty": func(b *httpserver.Builder) *httpserver.Builder {
			return b.TLS(&tls.Config{MinVersion: tls.VersionTLS12})
		},
	} {
		t.Run(name, func(t *testing.T) {
			logger, logs := newLogger()
			mustBuild(t, set(httpserver.New(okHandler())).Logger(logger))
			if out := logs.String(); out != "" {
				t.Errorf("log = %q, want nothing", out)
			}
		})
	}
}

// fakeListener is a net.Listener that is never bound and reports addr as its address.
type fakeListener struct {
	addr net.Addr
}

func (fakeListener) Accept() (net.Conn, error) { return nil, net.ErrClosed }
func (fakeListener) Close() error              { return nil }
func (l fakeListener) Addr() net.Addr          { return l.addr }

func TestCheckListenerIsSilentOnLoopback(t *testing.T) {
	var lc net.ListenConfig
	l, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	t.Cleanup(func() { _ = l.Close() })
	logger, logs := newLogger()
	srv := mustBuild(t, httpserver.New(okHandler()).Addr("127.0.0.1:0"))
	httpserver.CheckListener(context.Background(), srv, l, logger)

	if out := logs.String(); out != "" {
		t.Errorf("log = %q, want nothing", out)
	}
}

func TestCheckListenerWarnsAboutPlainHTTPOnAllInterfaces(t *testing.T) {
	l := fakeListener{addr: &net.TCPAddr{IP: net.IPv4zero, Port: 8080}}
	logger, logs := newLogger()
	srv := mustBuild(t, httpserver.New(okHandler()).Addr("127.0.0.1:0"))
	httpserver.CheckListener(context.Background(), srv, l, logger)

	out := logs.String()
	if !strings.Contains(out, "level=WARN") || !strings.Contains(out, plainHTTPWarning) {
		t.Errorf("log %q lacks the plain HTTP warning", out)
	}
	if !strings.Contains(out, "addr=0.0.0.0:8080") {
		t.Errorf("log %q does not name the bound address", out)
	}
}

func TestCheckListenerIsSilentForTLS(t *testing.T) {
	l := fakeListener{addr: &net.TCPAddr{IP: net.IPv4zero, Port: 8443}}
	logger, logs := newLogger()
	srv := mustBuild(t, httpserver.New(okHandler()).TLS(&tls.Config{MinVersion: tls.VersionTLS12}))
	httpserver.CheckListener(context.Background(), srv, l, logger)

	if out := logs.String(); out != "" {
		t.Errorf("log = %q, want nothing", out)
	}
}

func TestCheckListenerIsSilentForAUnixSocket(t *testing.T) {
	l := fakeListener{addr: &net.UnixAddr{Name: "/run/app.sock", Net: "unix"}}
	logger, logs := newLogger()

	httpserver.CheckListener(context.Background(), &http.Server{}, l, logger)

	if out := logs.String(); out != "" {
		t.Errorf("log = %q, want nothing", out)
	}
}

func TestNewLogsAndSecuresAHostRejection(t *testing.T) {
	logger, logs := newLogger()
	srv := mustBuild(t, httpserver.New(okHandler()).Logger(logger).Addr("127.0.0.1:0"))
	r := httptest.NewRequest(http.MethodGet, "/jobs", nil)
	r.Host = "evil.example"
	rec := httptest.NewRecorder()

	srv.Handler.ServeHTTP(rec, r)

	assertEnvelope(t, rec, http.StatusMisdirectedRequest, "misdirected_request")
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	out := logs.String()
	for _, want := range []string{"http request", "path=/jobs", "status=421"} {
		if !strings.Contains(out, want) {
			t.Errorf("log %q lacks %q", out, want)
		}
	}
}

func TestNewAllowsConfiguredHostsAndOrigins(t *testing.T) {
	srv := mustBuild(t, httpserver.New(okHandler()).
		AllowedHosts("app.example").
		AllowedOrigins("https://app.example"),
	)

	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Host = "app.example"
	r.Header.Set("Origin", "https://app.example")
	rec := httptest.NewRecorder()
	srv.Handler.ServeHTTP(rec, r)
	if rec.Code != http.StatusOK {
		t.Errorf("allowed host and origin: status = %d, want 200", rec.Code)
	}

	r = localRequest(http.MethodGet, "/", nil)
	r.Header.Set("Origin", "https://other.example")
	rec = httptest.NewRecorder()
	srv.Handler.ServeHTTP(rec, r)
	assertEnvelope(t, rec, http.StatusForbidden, "forbidden_origin")
}

func TestNewRecoversAHandlerPanic(t *testing.T) {
	logger, logs := newLogger()
	srv := mustBuild(t, httpserver.New(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("boom")
	})).Logger(logger).Addr("127.0.0.1:0"))
	rec := httptest.NewRecorder()

	srv.Handler.ServeHTTP(rec, localRequest(http.MethodGet, "/", nil))

	assertEnvelope(t, rec, http.StatusInternalServerError, "internal_error")
	if out := logs.String(); !strings.Contains(out, "level=ERROR") || !strings.Contains(out, "http handler panic") {
		t.Errorf("log %q lacks the panic", out)
	}
}

func TestNewAuthenticatesAllButTheUnauthenticatedPaths(t *testing.T) {
	srv := mustBuild(t, httpserver.New(okHandler()).
		BearerTokenFunc(func() string { return "secret" }, securityctx.User("alice")).
		UnauthenticatedPaths("/livez"),
	)
	serve := func(path, authorization string) *httptest.ResponseRecorder {
		r := localRequest(http.MethodGet, path, nil)
		if authorization != "" {
			r.Header.Set("Authorization", authorization)
		}
		rec := httptest.NewRecorder()
		srv.Handler.ServeHTTP(rec, r)
		return rec
	}

	if rec := serve("/livez", ""); rec.Code != http.StatusOK {
		t.Errorf("/livez without a token: status = %d, want 200", rec.Code)
	}
	rec := serve("/jobs", "")
	assertEnvelope(t, rec, http.StatusUnauthorized, "unauthorized")
	if got := rec.Header().Get("WWW-Authenticate"); got != "Bearer" {
		t.Errorf("WWW-Authenticate = %q, want Bearer", got)
	}
	assertEnvelope(t, serve("/jobs", "Bearer wrong"), http.StatusUnauthorized, "unauthorized")
	if rec := serve("/jobs", "Bearer secret"); rec.Code != http.StatusOK {
		t.Errorf("/jobs with the token: status = %d, want 200", rec.Code)
	}
}

func TestNewAuthenticatorUsesIt(t *testing.T) {
	srv := mustBuild(t, httpserver.New(okHandler()).Authenticator(httpserver.Static(httpserver.BearerToken(func() string { return "t" }, securityctx.User("alice")))))
	rec := httptest.NewRecorder()
	srv.Handler.ServeHTTP(rec, localRequest(http.MethodGet, "/", nil))
	assertEnvelope(t, rec, http.StatusUnauthorized, "unauthorized")
}

func TestNewWithoutAuthenticatorServesEveryPath(t *testing.T) {
	srv := mustBuild(t, httpserver.New(okHandler()))
	rec := httptest.NewRecorder()
	srv.Handler.ServeHTTP(rec, localRequest(http.MethodGet, "/jobs", nil))
	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", rec.Code)
	}
}

func TestCheckListenerGivenANilLoggerWarnsOnTheDefaultLogger(t *testing.T) {
	logs := setDefaultLogger(t)
	l := fakeListener{addr: &net.TCPAddr{IP: net.IPv4zero, Port: 8080}}
	srv := mustBuild(t, httpserver.New(okHandler()).Addr("127.0.0.1:0"))
	httpserver.CheckListener(context.Background(), srv, l, nil)

	if out := logs.String(); !strings.Contains(out, plainHTTPWarning) {
		t.Errorf("default log = %q lacks the plain HTTP warning", out)
	}
}

// chainAuth accepts a request carrying "Authorization: ok" and counts every call.
type chainAuth struct{ calls int }

func (a *chainAuth) Authenticate(r *http.Request) (securityctx.Principal, error) {
	a.calls++
	if r.Header.Get("Authorization") != "ok" {
		return securityctx.Principal{}, errors.New("no credentials")
	}
	return securityctx.User("alice"), nil
}

func (a *chainAuth) Challenge() string { return "Bearer" }

// TestBuildChainOrder configures every step Build can install and shows that a request a step
// refuses reaches no later one, while the steps ahead of it still act on it.
func TestBuildChainOrder(t *testing.T) {
	const origin = "https://app.example.com"
	auth := &chainAuth{}
	var handlerCalls int
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handlerCalls++
		if httpserver.RequestID(r.Context()) == "" {
			t.Error("RequestID is empty in the handler")
		}
		w.WriteHeader(http.StatusOK)
	})
	logger, logs := testLogger()
	srv := mustBuild(t, httpserver.New(handler).
		Logger(logger).
		AllowedHosts("api.example.com").
		AllowedOrigins(origin).
		CORS(httpserver.CORSOptions{Methods: []string{http.MethodGet}}).
		Authenticator(httpserver.Static(auth)).
		CacheControl("max-age=60"))

	counts := func() [2]int { return [2]int{auth.calls, handlerCalls} }

	for _, c := range []struct {
		name    string
		method  string
		host    string
		headers []string
		status  int
		want    [2]int // authenticator and handler calls
		cors    bool
		noStore bool
	}{
		{"wrong host", http.MethodGet, "evil.example.net", []string{"Origin", origin}, http.StatusMisdirectedRequest, [2]int{}, false, true},
		{"unlisted origin", http.MethodGet, "api.example.com", []string{"Origin", "https://evil.example.net"}, http.StatusForbidden, [2]int{}, false, true},
		{"preflight", http.MethodOptions, "api.example.com", []string{"Origin", origin, "Access-Control-Request-Method", "GET"}, http.StatusNoContent, [2]int{}, true, false},
		{"unauthenticated", http.MethodGet, "api.example.com", []string{"Origin", origin}, http.StatusUnauthorized, [2]int{1, 0}, true, true},
		{"authenticated", http.MethodGet, "api.example.com", []string{"Origin", origin, "Authorization", "ok"}, http.StatusOK, [2]int{1, 1}, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			auth.calls, handlerCalls = 0, 0
			logs.Reset()
			r := httptest.NewRequest(c.method, "/", nil)
			r.Host = c.host
			r.Header.Set("X-Request-Id", "req-1")
			for i := 0; i+1 < len(c.headers); i += 2 {
				r.Header.Set(c.headers[i], c.headers[i+1])
			}
			rec := httptest.NewRecorder()
			srv.Handler.ServeHTTP(rec, r)

			if rec.Code != c.status {
				t.Errorf("status = %d, want %d", rec.Code, c.status)
			}
			if got := counts(); got != c.want {
				t.Errorf("authenticator and handler calls = %v, want %v", got, c.want)
			}
			if got := rec.Header().Get("X-Request-Id"); got != "req-1" {
				t.Errorf("X-Request-Id = %q, want req-1", got)
			}
			if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
				t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
			}
			if got := rec.Header().Get("Access-Control-Allow-Origin") != ""; got != c.cors {
				t.Errorf("CORS header present = %t, want %t", got, c.cors)
			}
			wantCache := "max-age=60"
			if c.noStore {
				wantCache = "no-store"
			}
			if got := rec.Header().Get("Cache-Control"); got != wantCache {
				t.Errorf("Cache-Control = %q, want %q", got, wantCache)
			}
			if out := logs.String(); !strings.Contains(out, "status="+strconv.Itoa(c.status)) || !strings.Contains(out, "request_id=req-1") {
				t.Errorf("log record = %q, want the status and request_id=req-1", out)
			}
		})
	}
}
