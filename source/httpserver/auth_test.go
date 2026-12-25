package httpserver_test

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"go.vipengele.org/commons/execctx"
	"go.vipengele.org/commons/logging"
	"go.vipengele.org/commons/securityctx"
	"go.vipengele.org/httpserver"
)

const secret = "s3cr3t-token"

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

func authRequest(header string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	if header != "" {
		req.Header.Set("Authorization", header)
	}
	return req
}

func TestBearerTokenAuthenticate(t *testing.T) {
	tests := []struct {
		name   string
		header string
		ok     bool
	}{
		{name: "missing header is rejected", header: "", ok: false},
		{name: "wrong scheme is rejected", header: "Basic " + secret, ok: false},
		{name: "scheme without token is rejected", header: "Bearer", ok: false},
		{name: "scheme with empty token is rejected", header: "Bearer ", ok: false},
		{name: "wrong token is rejected", header: "Bearer wrong", ok: false},
		{name: "token prefix is rejected", header: "Bearer " + secret[:4], ok: false},
		{name: "correct token is accepted", header: "Bearer " + secret, ok: true},
		{name: "scheme is case-insensitive", header: "bEaReR " + secret, ok: true},
	}
	a := httpserver.BearerToken(func() string { return secret }, securityctx.User("alice"))
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, err := a.Authenticate(authRequest(tt.header))
			if (err == nil) != tt.ok {
				t.Fatalf("Authenticate() = %v, want ok = %v", err, tt.ok)
			}
			if err == nil && p != securityctx.User("alice") {
				t.Errorf("Authenticate() principal = %q %q, want the configured one", p.Kind(), p.ID())
			}
			if err != nil && strings.Contains(err.Error(), secret) {
				t.Errorf("error %q contains the token", err)
			}
		})
	}
}

func TestBearerTokenRotationTakesEffectAtOnce(t *testing.T) {
	var current atomic.Value
	current.Store("old-token")
	a := httpserver.BearerToken(func() string { return current.Load().(string) }, securityctx.User("alice"))

	if _, err := a.Authenticate(authRequest("Bearer old-token")); err != nil {
		t.Fatalf("old token before rotation: %v", err)
	}
	current.Store("new-token")
	if _, err := a.Authenticate(authRequest("Bearer old-token")); err == nil {
		t.Error("old token after rotation is accepted")
	}
	if _, err := a.Authenticate(authRequest("Bearer new-token")); err != nil {
		t.Errorf("new token after rotation: %v", err)
	}
}

func TestBearerTokenEmptyExpectedTokenRejectsEveryRequest(t *testing.T) {
	a := httpserver.BearerToken(func() string { return "" }, securityctx.User("alice"))
	for _, header := range []string{"", "Bearer ", "Bearer x"} {
		if _, err := a.Authenticate(authRequest(header)); err == nil {
			t.Errorf("Authenticate(%q) accepted with an empty expected token", header)
		}
	}
}

func TestBearerTokenNilFuncRejectsEveryRequest(t *testing.T) {
	a := httpserver.BearerToken(nil, securityctx.User("alice"))
	if _, err := a.Authenticate(authRequest("Bearer " + secret)); err == nil {
		t.Error("Authenticate accepted with a nil token func")
	}
}

func TestBearerTokenInvalidPrincipalRejectsEveryRequest(t *testing.T) {
	for name, p := range map[string]securityctx.Principal{
		"nil principal":      nil,
		"empty user":         securityctx.User(""),
		"user with newline":  securityctx.User("alice\nbob"),
		"service with space": securityctx.System("bill ing"),
	} {
		t.Run(name, func(t *testing.T) {
			a := httpserver.BearerToken(func() string { return secret }, p)
			for _, header := range []string{"", "Bearer wrong", "Bearer " + secret} {
				if _, err := a.Authenticate(authRequest(header)); err == nil {
					t.Errorf("Authenticate(%q) accepted with an invalid principal", header)
				}
			}
			rec := serveRejected(t, a, nil)
			assertEnvelope(t, rec, http.StatusUnauthorized, "unauthorized")
		})
	}
}

func TestBearerTokenChallenge(t *testing.T) {
	if got := httpserver.BearerToken(func() string { return secret }, securityctx.User("alice")).Challenge(); got != "Bearer" {
		t.Errorf("Challenge() = %q, want %q", got, "Bearer")
	}
}

func serveAuth(t *testing.T, urlPath, header string) *httptest.ResponseRecorder {
	t.Helper()
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(handlerRan))
	})
	h := httpserver.RequireAuth(
		httpserver.BearerToken(func() string { return secret }, securityctx.User("alice")),
		"/livez", "/probe/",
	)(ok)
	req := authRequest(header)
	req.URL.Path = urlPath
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, withExecutionContext(t, req))
	return rec
}

// withExecutionContext returns r with an execution context, as the request-ID middleware of a
// server built by the Builder gives it, which RequireAuth needs to establish a security context.
func withExecutionContext(t *testing.T, r *http.Request) *http.Request {
	t.Helper()
	ctx, end := execctx.NewUnitOfWork(r.Context())
	t.Cleanup(end)
	return r.WithContext(ctx)
}

func TestRequireAuthUnauthenticatedPaths(t *testing.T) {
	tests := []struct {
		path string
		open bool
	}{
		{path: "/livez", open: true},
		{path: "/x/../livez", open: false},
		{path: "//livez", open: false},
		{path: "livez", open: false},
		{path: "/livezz", open: false},
		{path: "/livez/", open: false},
		{path: "/livez/x", open: false},
		{path: "/probe/", open: true},
		{path: "/probe/x", open: true},
		{path: "/probe/x/y", open: true},
		{path: "/probe/x/../y", open: false},
		{path: "/probe", open: false},
		{path: "/probe/./x", open: false},
		{path: "/probe/..", open: false},
		{path: "/probe/../jobs", open: false},
		{path: "/prober/", open: false},
		{path: "/", open: false},
		{path: "/jobs", open: false},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			rec := serveAuth(t, tt.path, "")
			want := http.StatusUnauthorized
			if tt.open {
				want = http.StatusOK
			}
			if rec.Code != want {
				t.Errorf("status = %d, want %d", rec.Code, want)
			}
			if ran := rec.Body.String() == handlerRan; ran != tt.open {
				t.Errorf("handler ran = %t, want %t", ran, tt.open)
			}
		})
	}
}

func serveAuthURL(t *testing.T, target string) *httptest.ResponseRecorder {
	t.Helper()
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(handlerRan))
	})
	h := httpserver.RequireAuth(
		httpserver.BearerToken(func() string { return secret }, securityctx.User("alice")),
		"/livez", "/probe/",
	)(ok)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, withExecutionContext(t, httptest.NewRequest(http.MethodGet, target, nil)))
	return rec
}

func TestRequireAuthEncodedSlashCannotReachAnOpenPath(t *testing.T) {
	tests := []struct {
		target string
		open   bool
	}{
		{target: "/livez", open: true},
		{target: "/probe/x", open: true},
		{target: "/x%2F..%2Flivez", open: false},
		{target: "/x%2f..%2flivez", open: false},
		{target: "/probe%2Fx", open: false},
		{target: "/probe/x%2Fy", open: false},
		{target: "/probe/x%2F..%2F..%2Fjobs", open: false},
	}
	for _, tt := range tests {
		t.Run(tt.target, func(t *testing.T) {
			rec := serveAuthURL(t, tt.target)
			want := http.StatusUnauthorized
			if tt.open {
				want = http.StatusOK
			}
			if rec.Code != want {
				t.Errorf("status = %d, want %d", rec.Code, want)
			}
			if ran := rec.Body.String() == handlerRan; ran != tt.open {
				t.Errorf("handler ran = %t, want %t", ran, tt.open)
			}
		})
	}
}

func TestRequireAuthPassesAnAuthenticatedRequest(t *testing.T) {
	rec := serveAuth(t, "/jobs", "Bearer "+secret)
	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if rec.Body.String() != handlerRan {
		t.Errorf("body = %q, want the handler's %q", rec.Body.String(), handlerRan)
	}
}

func TestRequireAuthRejectionCarriesChallengeAndEnvelope(t *testing.T) {
	rec := serveAuth(t, "/jobs", "Bearer wrong")

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusUnauthorized)
	}
	if got := rec.Header().Get("WWW-Authenticate"); got != "Bearer" {
		t.Errorf("WWW-Authenticate = %q, want %q", got, "Bearer")
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", got)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"code": "unauthorized"`) {
		t.Errorf("body %q lacks the unauthorized code", body)
	}
	if strings.Contains(body, secret) || strings.Contains(body, "wrong") {
		t.Errorf("body %q echoes a credential", body)
	}
}

// challenging is an authenticator that rejects every request with the challenge it holds.
type challenging string

func (challenging) Authenticate(*http.Request) (securityctx.Principal, error) {
	return nil, errors.New("no credentials")
}

func (c challenging) Challenge() string { return string(c) }

// serveRejected builds a server rejecting every request through a, with the error handler h
// when it is not nil, and serves it one GET of /x.
func serveRejected(t *testing.T, a httpserver.Authenticator, h httpserver.ErrorHandler) *httptest.ResponseRecorder {
	t.Helper()
	b := httpserver.New(okHandler()).Authenticator(httpserver.Static(a))
	if h != nil {
		b = b.ErrorHandler(h)
	}
	return serveBuilt(t, b)
}

func TestRequireAuthChallengeSurvivesAHandler(t *testing.T) {
	h := testHandler{handle: func(_ *http.Request, _ *httpserver.Rejection, resp *httpserver.Response) {
		resp.Header().Set("WWW-Authenticate", "Basic")
		resp.Header().Del("Www-Authenticate")
		resp.Body("text/plain", []byte("denied"))
	}}
	rec := serveRejected(t, httpserver.BearerToken(func() string { return secret }, securityctx.User("alice")), h)

	if rec.Code != http.StatusUnauthorized || rec.Body.String() != "denied" {
		t.Errorf("got %d %q, want 401 from the handler", rec.Code, rec.Body)
	}
	if got := rec.Header().Values("WWW-Authenticate"); len(got) != 1 || got[0] != "Bearer" {
		t.Errorf("WWW-Authenticate = %q, want [Bearer]", got)
	}
}

func TestRequireAuthEmptyChallengeOmitsTheHeader(t *testing.T) {
	rec := serveRejected(t, challenging(""), nil)

	assertEnvelope(t, rec, http.StatusUnauthorized, "unauthorized")
	if _, ok := rec.Header()["Www-Authenticate"]; ok {
		t.Errorf("WWW-Authenticate = %q, want no header", rec.Header().Values("WWW-Authenticate"))
	}
}

func TestRequireAuthRedirectGetsNoStoreAndNoChallenge(t *testing.T) {
	h := testHandler{handle: func(_ *http.Request, _ *httpserver.Rejection, resp *httpserver.Response) {
		resp.Status(http.StatusSeeOther)
		resp.Header().Set("Location", "/login")
	}}
	rec := serveRejected(t, challenging("Bearer"), h)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != "/login" {
		t.Errorf("Location = %q, want /login", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	if _, ok := rec.Header()["Www-Authenticate"]; ok {
		t.Errorf("WWW-Authenticate = %q, want no header on a redirect", rec.Header().Values("WWW-Authenticate"))
	}
}

// serveSession builds b and serves it one request of target with the Accept header accept, when
// it is not empty, and no session cookie.
func serveSession(t *testing.T, b *httpserver.Builder, method, target, accept string) *httptest.ResponseRecorder {
	t.Helper()
	srv, err := b.Build(context.Background())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	r := httptest.NewRequest(method, target, nil)
	r.Host = "localhost"
	if accept != "" {
		r.Header.Set("Accept", accept)
	}
	rec := httptest.NewRecorder()
	srv.Handler.ServeHTTP(rec, r)
	return rec
}

// sessionServer is the worked example's configuration: the session authenticator's factory and
// ProblemDetails.
func sessionServer() *httpserver.Builder {
	return httpserver.New(okHandler()).
		Authenticator(newSessions(noSessions{})).
		ErrorHandler(httpserver.ProblemDetails())
}

func TestSessionRedirectsANavigationalGetToTheLoginPage(t *testing.T) {
	tests := []struct {
		name     string
		method   string
		target   string
		location string
	}{
		{name: "path", method: http.MethodGet, target: "/orders", location: "/login?next=%2Forders"},
		{name: "path and query", method: http.MethodGet, target: "/orders?page=2", location: "/login?next=%2Forders%3Fpage%3D2"},
		{name: "HEAD", method: http.MethodHead, target: "/orders", location: "/login?next=%2Forders"},
		{name: "path read as another host", method: http.MethodGet, target: "//evil.example/orders", location: "/login"},
		// A backslash in the path reaches the handler escaped, so next never begins with "/\".
		{name: "backslash path", method: http.MethodGet, target: `/\evil.example`, location: "/login?next=%2F%255Cevil.example"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := serveSession(t, sessionServer(), tt.method, tt.target, "text/html,application/xhtml+xml")

			if rec.Code != http.StatusSeeOther {
				t.Fatalf("status = %d, want 303", rec.Code)
			}
			if got := rec.Header().Get("Location"); got != tt.location {
				t.Errorf("Location = %q, want %q", got, tt.location)
			}
			if got := rec.Header().Get("Cache-Control"); got != "no-store" {
				t.Errorf("Cache-Control = %q, want no-store", got)
			}
			if strings.Contains(rec.Header().Get("Location"), `\`) {
				t.Errorf("Location = %q carries a backslash", rec.Header().Get("Location"))
			}
		})
	}
}

func TestSessionLeavesEveryOtherClientToProblemDetails(t *testing.T) {
	tests := []struct {
		name   string
		method string
		accept string
	}{
		{name: "API GET", method: http.MethodGet, accept: "application/json"},
		{name: "GET without Accept", method: http.MethodGet, accept: ""},
		{name: "browser POST", method: http.MethodPost, accept: "text/html"},
		{name: "API POST", method: http.MethodPost, accept: "application/json"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := serveSession(t, sessionServer(), tt.method, "/orders", tt.accept)

			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401", rec.Code)
			}
			if got := rec.Header().Get("Content-Type"); got != "application/problem+json" {
				t.Errorf("Content-Type = %q, want application/problem+json", got)
			}
			if body := rec.Body.String(); !strings.Contains(body, `"code":"unauthorized"`) {
				t.Errorf("body %q lacks the unauthorized code", body)
			}
			if got := rec.Header().Get("Location"); got != "" {
				t.Errorf("Location = %q, want none", got)
			}
		})
	}
}

func TestSessionServesThePathsItsFactoryOpens(t *testing.T) {
	for _, path := range []string{"/login", "/callback"} {
		t.Run(path, func(t *testing.T) {
			rec := serveSession(t, sessionServer(), http.MethodGet, path, "text/html")

			if rec.Code != http.StatusOK || rec.Body.String() != handlerRan {
				t.Errorf("got %d %q, want 200 from the handler", rec.Code, rec.Body)
			}
		})
	}
}

// withBindingHandler wraps factory so that it also registers h through its Binding.
func withBindingHandler(factory func(*httpserver.Binding) httpserver.Authenticator, h httpserver.ErrorHandler) func(*httpserver.Binding) httpserver.Authenticator {
	return func(b *httpserver.Binding) httpserver.Authenticator {
		b.ErrorHandler(h)
		return factory(b)
	}
}

func TestSessionHandlersOrderAgainstTheServices(t *testing.T) {
	service := answering(0, http.StatusTeapot, "service")
	factory := withBindingHandler(newSessions(noSessions{}), answering(0, http.StatusConflict, "factory"))

	// The service's handler is registered before the factory and after it, so the tie is not
	// decided by the order of the Builder calls.
	builders := map[string]func() *httpserver.Builder{
		"service handler first": func() *httpserver.Builder {
			return httpserver.New(okHandler()).ErrorHandler(service).Authenticator(factory)
		},
		"factory first": func() *httpserver.Builder {
			return httpserver.New(okHandler()).Authenticator(factory).ErrorHandler(service)
		},
	}
	tests := []struct {
		name   string
		accept string
		status int
	}{
		{name: "OrderAuthenticator runs before order 0", accept: "text/html", status: http.StatusSeeOther},
		{name: "the service wins a tie at order 0", accept: "application/json", status: http.StatusTeapot},
	}
	for name, build := range builders {
		for _, tt := range tests {
			t.Run(name+"/"+tt.name, func(t *testing.T) {
				rec := serveSession(t, build(), http.MethodGet, "/orders", tt.accept)
				if rec.Code != tt.status {
					t.Errorf("status = %d %q, want %d", rec.Code, rec.Body, tt.status)
				}
			})
		}
	}
}

func TestSessionReplacedFactoryAddsNothing(t *testing.T) {
	replaced := func(b *httpserver.Binding) httpserver.Authenticator {
		b.UnauthenticatedPaths("/orders")
		b.ErrorHandler(answering(httpserver.OrderAuthenticator-1, http.StatusTeapot, "replaced"))
		return challenging("")
	}
	build := func() *httpserver.Builder {
		return httpserver.New(okHandler()).
			Authenticator(replaced).
			Authenticator(newSessions(noSessions{})).
			ErrorHandler(httpserver.ProblemDetails())
	}
	tests := []struct {
		name   string
		path   string
		accept string
		status int
	}{
		{name: "its path is not open", path: "/orders", accept: "text/html", status: http.StatusSeeOther},
		{name: "its handler does not answer", path: "/orders", accept: "application/json", status: http.StatusUnauthorized},
		{name: "the last factory's path is open", path: "/login", accept: "text/html", status: http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := serveSession(t, build(), http.MethodGet, tt.path, tt.accept)
			if rec.Code != tt.status {
				t.Errorf("status = %d %q, want %d", rec.Code, rec.Body, tt.status)
			}
		})
	}
}

// responding is an authenticator that rejects every request with the challenge "Bearer" and
// answers it with respond.
type responding func(w http.ResponseWriter, r *http.Request, err error) bool

func (responding) Authenticate(*http.Request) (securityctx.Principal, error) {
	return nil, errors.New("no credentials")
}

func (responding) Challenge() string { return "Bearer" }

func (f responding) RespondUnauthenticated(w http.ResponseWriter, r *http.Request, err error) bool {
	return f(w, r, err)
}

// serveResponding builds a server rejecting every request through a, logging at Debug level, with
// an error handler that answers every rejection with the body "chain", and serves it one GET of /x
// carrying the request ID "req-1". It returns the response and the log.
func serveResponding(t *testing.T, a httpserver.Authenticator) (*httptest.ResponseRecorder, string) {
	t.Helper()
	var logs bytes.Buffer
	logger := logging.Wrap(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}), logging.HandlerOptions{})
	chain := testHandler{handle: func(_ *http.Request, _ *httpserver.Rejection, resp *httpserver.Response) {
		resp.Body("text/plain", []byte("chain"))
	}}
	srv, err := httpserver.New(okHandler()).Logger(logger).Authenticator(httpserver.Static(a)).ErrorHandler(chain).Build(context.Background())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	r := httptest.NewRequest(http.MethodGet, "/x", nil)
	r.Host = "127.0.0.1"
	r.Header.Set("X-Request-Id", "req-1")
	rec := httptest.NewRecorder()
	srv.Handler.ServeHTTP(rec, r)
	return rec, logs.String()
}

// assertRejected fails unless rec is the 401 the error handler chain answered, with the challenge.
func assertRejected(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if rec.Code != http.StatusUnauthorized || rec.Body.String() != "chain" {
		t.Errorf("got %d %q, want the 401 from the chain", rec.Code, rec.Body)
	}
	if got := rec.Header().Get("WWW-Authenticate"); got != "Bearer" {
		t.Errorf("WWW-Authenticate = %q, want Bearer", got)
	}
}

func TestUnauthenticatedResponderTrueAnswersTheRequest(t *testing.T) {
	var gotErr error
	var gotHeader http.Header
	rec, logs := serveResponding(t, responding(func(w http.ResponseWriter, _ *http.Request, err error) bool {
		gotErr = err
		gotHeader = w.Header().Clone()
		w.Header().Set("Location", "/login")
		w.WriteHeader(http.StatusSeeOther)
		return true
	}))

	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" || rec.Body.Len() != 0 {
		t.Errorf("got %d %q %q, want the responder's 303 alone", rec.Code, rec.Header().Get("Location"), rec.Body)
	}
	if got := gotHeader.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control seen by the responder = %q, want no-store", got)
	}
	if _, ok := gotHeader["Www-Authenticate"]; ok {
		t.Errorf("responder saw WWW-Authenticate %q, want none", gotHeader.Values("WWW-Authenticate"))
	}
	if _, ok := rec.Header()["Www-Authenticate"]; ok {
		t.Errorf("WWW-Authenticate = %q, want none", rec.Header().Values("WWW-Authenticate"))
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	if gotErr == nil || gotErr.Error() != "no credentials" {
		t.Errorf("err = %v, want the error of Authenticate", gotErr)
	}
	for _, line := range strings.Split(strings.TrimSpace(logs), "\n") {
		if !strings.Contains(line, "http request") {
			continue
		}
		if n := countRequestIDReq1(line); n != 1 {
			t.Errorf("record %q carries request_id=req-1 %d times, want once", line, n)
		}
	}
	for _, want := range []string{"level=DEBUG", `error="no credentials"`} {
		if !strings.Contains(logs, want) {
			t.Errorf("log %q lacks %q", logs, want)
		}
	}
}

func TestRequireAuthSetsNoStoreBeforeTheResponder(t *testing.T) {
	a := responding(func(w http.ResponseWriter, _ *http.Request, _ error) bool {
		w.WriteHeader(http.StatusSeeOther)
		return true
	})
	h := httpserver.RequireAuth(a)(http.NotFoundHandler())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/orders", nil))

	// Result snapshots the headers at WriteHeader, which is what a client receives.
	if got := rec.Result().Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control sent = %q, want no-store", got)
	}
}

func TestUnauthenticatedResponderFalseRaisesThe401(t *testing.T) {
	tests := map[string]httpserver.Authenticator{
		"returns false":   responding(func(http.ResponseWriter, *http.Request, error) bool { return false }),
		"not implemented": challenging("Bearer"),
	}
	for name, a := range tests {
		t.Run(name, func(t *testing.T) {
			rec, logs := serveResponding(t, a)

			assertRejected(t, rec)
			var lines []string
			for _, line := range strings.Split(strings.TrimSpace(logs), "\n") {
				if strings.Contains(line, "http request unauthenticated") {
					lines = append(lines, line)
				}
			}
			if len(lines) != 1 {
				t.Fatalf("log %q has %d unauthenticated records, want 1", logs, len(lines))
			}
			line := lines[0]
			for _, want := range []string{"level=DEBUG", `error="no credentials"`} {
				if !strings.Contains(line, want) {
					t.Errorf("record %q lacks %q", line, want)
				}
			}
			if n := countRequestIDReq1(line); n != 1 {
				t.Errorf("record %q carries request_id=req-1 %d times, want once", line, n)
			}
		})
	}
}

func TestUnauthenticatedResponderHeadersSetBeforeFalseAreRemoved(t *testing.T) {
	rec, _ := serveResponding(t, responding(func(w http.ResponseWriter, _ *http.Request, _ error) bool {
		w.Header().Set("Location", "/login")
		w.Header().Set("Set-Cookie", "next=/x")
		w.Header().Del("X-Content-Type-Options")
		return false
	}))

	assertRejected(t, rec)
	for _, k := range []string{"Location", "Set-Cookie"} {
		if v, ok := rec.Header()[k]; ok {
			t.Errorf("%s = %q, want none on the 401", k, v)
		}
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
	}
}

func TestUnauthenticatedResponderFalseAfterAWriteIsLoggedAndKept(t *testing.T) {
	rec, logs := serveResponding(t, responding(func(w http.ResponseWriter, _ *http.Request, _ error) bool {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte("partial"))
		return false
	}))

	if rec.Code != http.StatusForbidden || rec.Body.String() != "partial" {
		t.Errorf("got %d %q, want the responder's 403 partial", rec.Code, rec.Body)
	}
	if !strings.Contains(logs, "level=ERROR") || !strings.Contains(logs, "returned false after the response began") {
		t.Errorf("log %q lacks the error line", logs)
	}
}

func TestUnauthenticatedResponderPanicReachesRecover(t *testing.T) {
	tests := map[string]struct {
		start func(http.ResponseWriter)
		abort bool
	}{
		"before a write": {start: func(w http.ResponseWriter) { w.Header().Set("Location", "/login") }},
		"after a write":  {start: func(w http.ResponseWriter) { _, _ = w.Write([]byte("partial")) }, abort: true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			a := responding(func(w http.ResponseWriter, _ *http.Request, _ error) bool {
				tt.start(w)
				panic("boom")
			})
			h := httpserver.Recover(logging.Discard())(httpserver.RequireAuth(a)(okHandler()))
			rec := httptest.NewRecorder()

			got := recoverServe(h, rec, httptest.NewRequest(http.MethodGet, "/x", nil))

			if tt.abort {
				if got != http.ErrAbortHandler {
					t.Errorf("panic = %v, want http.ErrAbortHandler", got)
				}
				if strings.Contains(rec.Body.String(), "internal_error") {
					t.Errorf("body %q carries an envelope after the response started", rec.Body)
				}
				return
			}
			if got != nil {
				t.Fatalf("panic = %v, want none", got)
			}
			assertEnvelope(t, rec, http.StatusInternalServerError, "internal_error")
			if v := rec.Header().Get("Location"); v != "" {
				t.Errorf("Location = %q, want the responder's headers dropped", v)
			}
		})
	}
}

func TestUnauthenticatedResponderWriterExposesTheUnderlyingWriter(t *testing.T) {
	var unwrapped http.ResponseWriter
	h := httpserver.RequireAuth(responding(func(w http.ResponseWriter, _ *http.Request, _ error) bool {
		if u, ok := w.(interface{ Unwrap() http.ResponseWriter }); ok {
			unwrapped = u.Unwrap()
		}
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Errorf("Flush() = %v, want nil", err)
		}
		return true
	}))(okHandler())
	rec := httptest.NewRecorder()

	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))

	if unwrapped != http.ResponseWriter(rec) {
		t.Errorf("Unwrap() = %v, want the underlying recorder", unwrapped)
	}
	if !rec.Flushed {
		t.Error("the flush did not reach the underlying recorder")
	}
}

func TestUnauthenticatedResponderCanHijack(t *testing.T) {
	const raw = "HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok"
	srv := httptest.NewServer(httpserver.RequireAuth(responding(func(w http.ResponseWriter, _ *http.Request, _ error) bool {
		conn, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Errorf("Hijack() = %v, want nil", err)
			return false
		}
		_, _ = rw.WriteString(raw)
		_ = rw.Flush()
		_ = conn.Close()
		return true
	}))(okHandler()))
	t.Cleanup(srv.Close)

	var d net.Dialer
	conn, err := d.DialContext(t.Context(), "tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_, _ = io.WriteString(conn, "GET /x HTTP/1.1\r\nHost: localhost\r\n\r\n")
	got, _ := io.ReadAll(bufio.NewReader(conn))

	if string(got) != raw {
		t.Errorf("connection carried %q, want only the hijacked response", got)
	}
}

func TestUnauthenticatedResponderHiddenByAnEmbeddingWrapperFallsBackTo401(t *testing.T) {
	called := false
	inner := responding(func(http.ResponseWriter, *http.Request, error) bool {
		called = true
		return true
	})
	wrapped := struct{ httpserver.Authenticator }{inner}

	rec, _ := serveResponding(t, wrapped)

	assertRejected(t, rec)
	if called {
		t.Error("RespondUnauthenticated was called through a wrapper that does not forward it")
	}
}

func TestBearerTokenIsNotAnUnauthenticatedResponder(t *testing.T) {
	if _, ok := httpserver.BearerToken(func() string { return secret }, securityctx.User("alice")).(httpserver.UnauthenticatedResponder); ok {
		t.Error("BearerToken implements UnauthenticatedResponder")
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

func TestUnauthenticatedResponderForwardedByAnEmbeddingWrapperAnswers(t *testing.T) {
	inner := responding(func(w http.ResponseWriter, _ *http.Request, _ error) bool {
		w.WriteHeader(http.StatusSeeOther)
		return true
	})
	wrapped := forwarding{Authenticator: inner, responder: inner}

	rec, _ := serveResponding(t, wrapped)

	if rec.Code != http.StatusSeeOther || rec.Body.String() == "chain" {
		t.Errorf("got %d %q, want the forwarded responder's 303", rec.Code, rec.Body)
	}
}

// forwarding wraps an Authenticator by embedding it and forwards RespondUnauthenticated to
// responder.
type forwarding struct {
	httpserver.Authenticator
	responder httpserver.UnauthenticatedResponder
}

func (f forwarding) RespondUnauthenticated(w http.ResponseWriter, r *http.Request, err error) bool {
	return f.responder.RespondUnauthenticated(w, r, err)
}

// authenticating is an authenticator that accepts every request as the principal it holds.
type authenticating struct{ principal securityctx.Principal }

func (a authenticating) Authenticate(*http.Request) (securityctx.Principal, error) {
	return a.principal, nil
}

func (authenticating) Challenge() string { return "Bearer" }

// securityRecorder is a handler that records the security context its request holds, and writes
// handlerRan.
type securityRecorder struct {
	called bool
	sc     securityctx.SecurityContext
	ok     bool
}

func (s *securityRecorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.called = true
	s.sc, s.ok = securityctx.From(r.Context())
	_, _ = w.Write([]byte(handlerRan))
}

// debugLogger returns a logger writing text records at Debug level and above to the buffer it
// returns.
func debugLogger() (*logging.Logger, *bytes.Buffer) {
	var buf bytes.Buffer
	return logging.Wrap(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}), logging.HandlerOptions{}), &buf
}

// serveX serves srv one GET of target carrying the request ID "req-1".
func serveX(srv *http.Server, target string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, target, nil)
	r.Host = "127.0.0.1"
	r.Header.Set("X-Request-Id", "req-1")
	rec := httptest.NewRecorder()
	srv.Handler.ServeHTTP(rec, r)
	return rec
}

func TestRequireAuthRunsTheHandlerAsTheAuthenticatedPrincipal(t *testing.T) {
	logger, logs := debugLogger()
	var (
		sc          securityctx.SecurityContext
		ok          bool
		executionID string
	)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sc, ok = securityctx.From(r.Context())
		executionID = execctx.ID(r.Context())
		logger.InfoContext(r.Context(), "handler record")
		_, _ = w.Write([]byte(handlerRan))
	})
	srv, err := httpserver.New(handler).Logger(logger).
		Authenticator(httpserver.Static(authenticating{securityctx.User("bob")})).
		Build(context.Background())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	rec := serveX(srv, "/x")

	if rec.Code != http.StatusOK || rec.Body.String() != handlerRan {
		t.Fatalf("got %d %q, want the handler's 200", rec.Code, rec.Body)
	}
	if !ok {
		t.Fatal("handler's context holds no security context")
	}
	if p := sc.Principal(); p != securityctx.User("bob") {
		t.Errorf("principal = %v, want the authenticator's user bob", p)
	}
	if executionID == "" || sc.ExecutionContextID() != executionID {
		t.Errorf("security context execution ID = %q, want the request's %q", sc.ExecutionContextID(), executionID)
	}
	if _, hasParent := sc.Parent(); hasParent {
		t.Error("security context has a parent, want none")
	}

	var handlerLine, accessLine string
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		switch {
		case strings.Contains(line, `msg="handler record"`):
			handlerLine = line
		case strings.Contains(line, `msg="http request"`):
			accessLine = line
		}
	}
	for _, want := range []string{
		"security_context.id=" + sc.ID(),
		"security_context.principal_kind=user",
		"security_context.principal_id=bob",
		"request_id=req-1",
	} {
		if !strings.Contains(handlerLine, want) {
			t.Errorf("handler record %q lacks %q", handlerLine, want)
		}
	}
	if accessLine == "" {
		t.Fatalf("log %q has no access record", logs)
	}
	if strings.Contains(accessLine, "security_context") {
		t.Errorf("access record %q carries a security context", accessLine)
	}
}

// account is an application's own Principal, holding one scope.
type account struct{ scope string }

func (*account) Kind() securityctx.Kind { return securityctx.KindUser }

func (*account) ID() string { return "bob" }

func (a *account) HasClaim(_ context.Context, c securityctx.Claim) (bool, error) {
	return c.Type() == "scope" && c.Value() == a.scope, nil
}

func TestRequireAuthHandsTheHandlerTheAuthenticatorsOwnPrincipal(t *testing.T) {
	want := &account{scope: "jobs:read"}
	next := &securityRecorder{}
	srv, err := httpserver.New(next).Authenticator(httpserver.Static(authenticating{want})).Build(context.Background())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	serveX(srv, "/x")

	if !next.ok || next.sc.Principal() != securityctx.Principal(want) {
		t.Fatalf("handler's principal = %v (held %t), want the authenticator's own value", next.sc.Principal(), next.ok)
	}
	has, err := next.sc.Principal().HasClaim(context.Background(), securityctx.ScopeClaim("jobs:read"))
	if !has || err != nil {
		t.Errorf("HasClaim(jobs:read) = %t, %v; want true, nil", has, err)
	}
}

func TestRequireAuthOpenPathPassesTheRequestUnchanged(t *testing.T) {
	ctx, end := execctx.Child(context.Background())
	defer end()
	ctx, err := securityctx.Establish(ctx, securityctx.System("gateway"))
	if err != nil {
		t.Fatalf("Establish: %v", err)
	}
	outer, _ := securityctx.From(ctx)
	next := &securityRecorder{}
	h := httpserver.RequireAuth(authenticating{securityctx.User("bob")}, "/livez")(next)

	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodGet, "/livez", nil))
	if !next.called || !next.ok || next.sc.ID() != outer.ID() {
		t.Errorf("open path: called %t, security context %q (held %t), want the caller's %q",
			next.called, next.sc.ID(), next.ok, outer.ID())
	}

	next = &securityRecorder{}
	h = httpserver.RequireAuth(authenticating{securityctx.User("bob")}, "/livez")(next)
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodGet, "/jobs", nil))
	parent, hasParent := next.sc.Parent()
	if !next.ok || next.sc.Principal() != securityctx.User("bob") || !hasParent || parent.ID() != outer.ID() {
		t.Errorf("authenticated path: security context %q as %v, parent %q (%t), want bob under %q",
			next.sc.ID(), next.sc.Principal(), parent.ID(), hasParent, outer.ID())
	}
}

func TestRequireAuthOpenPathOfABuiltServerEstablishesNothing(t *testing.T) {
	next := &securityRecorder{}
	srv, err := httpserver.New(next).Authenticator(httpserver.Static(authenticating{securityctx.User("bob")})).
		UnauthenticatedPaths("/livez").Build(context.Background())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	rec := serveX(srv, "/livez")

	if rec.Code != http.StatusOK || !next.called {
		t.Fatalf("got %d, handler called %t, want the handler's 200", rec.Code, next.called)
	}
	if next.ok {
		t.Errorf("open path's handler holds security context %q, want none", next.sc.ID())
	}
}

func TestRequireAuthFailedCheckEstablishesNothing(t *testing.T) {
	type seen struct{ called, ok bool }
	tests := map[string]func(*seen) httpserver.Authenticator{
		"rejected through the chain": func(*seen) httpserver.Authenticator { return challenging("Bearer") },
		"answered by the responder": func(s *seen) httpserver.Authenticator {
			return responding(func(w http.ResponseWriter, r *http.Request, _ error) bool {
				s.called = true
				_, s.ok = securityctx.From(r.Context())
				w.WriteHeader(http.StatusSeeOther)
				return true
			})
		},
	}
	for name, authenticator := range tests {
		t.Run(name, func(t *testing.T) {
			var s seen
			chain := testHandler{handle: func(r *http.Request, _ *httpserver.Rejection, _ *httpserver.Response) {
				s.called = true
				_, s.ok = securityctx.From(r.Context())
			}}
			next := &securityRecorder{}
			srv, err := httpserver.New(next).Authenticator(httpserver.Static(authenticator(&s))).
				ErrorHandler(chain).Build(context.Background())
			if err != nil {
				t.Fatalf("Build: %v", err)
			}

			serveX(srv, "/x")

			if next.called {
				t.Error("handler ran for a request that failed authentication")
			}
			if !s.called {
				t.Fatal("neither the chain nor the responder answered the request")
			}
			if s.ok {
				t.Error("the rejected request holds a security context")
			}
		})
	}
}

func TestRequireAuthInvalidPrincipalAnswersAServerError(t *testing.T) {
	for name, principal := range map[string]securityctx.Principal{
		"nil principal": nil,
		"empty user":    securityctx.User(""),
	} {
		t.Run(name, func(t *testing.T) {
			logger, logs := debugLogger()
			var (
				chainOK bool
				code    httpserver.Code
			)
			chain := testHandler{
				handles: func(r *http.Request, rej *httpserver.Rejection) bool {
					_, chainOK = securityctx.From(r.Context())
					code = rej.Code
					return false
				},
			}
			next := &securityRecorder{}
			srv, err := httpserver.New(next).Logger(logger).
				Authenticator(httpserver.Static(authenticating{principal})).
				ErrorHandler(chain).Build(context.Background())
			if err != nil {
				t.Fatalf("Build: %v", err)
			}

			rec := serveX(srv, "/x")

			assertEnvelope(t, rec, http.StatusInternalServerError, "internal_error")
			if next.called {
				t.Error("handler ran though the security context was not established")
			}
			if code != httpserver.CodeInternal || chainOK {
				t.Errorf("chain saw code %q, security context held %t, want internal_error and none", code, chainOK)
			}
			var line string
			for _, l := range strings.Split(logs.String(), "\n") {
				if strings.Contains(l, "security context not established") {
					line = l
				}
			}
			for _, want := range []string{"level=ERROR", "invalid principal", "request_id=req-1", "path=/x"} {
				if !strings.Contains(line, want) {
					t.Errorf("record %q lacks %q", line, want)
				}
			}
		})
	}
}

func TestRequireAuthWithoutAnExecutionContextAnswersAServerError(t *testing.T) {
	next := &securityRecorder{}
	h := httpserver.RequireAuth(httpserver.BearerToken(func() string { return secret }, securityctx.User("alice")))(next)
	rec := httptest.NewRecorder()

	h.ServeHTTP(rec, authRequest("Bearer "+secret))

	assertEnvelope(t, rec, http.StatusInternalServerError, "internal_error")
	if next.called {
		t.Error("handler ran though the request holds no execution context")
	}
}

func TestStartedServerRequestsDoNotInheritTheStartContextsPrincipal(t *testing.T) {
	root, end := execctx.Child(context.Background())
	defer end()
	ctx, err := securityctx.Establish(root, securityctx.System("billing"))
	if err != nil {
		t.Fatalf("Establish: %v", err)
	}
	next := &securityRecorder{}
	srv, err := httpserver.New(next).BearerTokenFunc(func() string { return secret }, securityctx.User("svc")).
		UnauthenticatedPaths("/public/").Build(context.Background())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	srv.Addr = "127.0.0.1:0"
	r, err := httpserver.Start(ctx, srv)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = r.Stop(context.Background()) }()

	get := func(path, token string) {
		t.Helper()
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://"+r.Addr().String()+path, nil)
		if err != nil {
			t.Fatalf("NewRequest: %v", err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200", path, resp.StatusCode)
		}
	}

	get("/public/x", "")
	if !next.called || next.ok {
		t.Errorf("open path: called %t, security context %q as %v, want none", next.called, next.sc.ID(), next.sc.Principal())
	}

	*next = securityRecorder{}
	get("/jobs", secret)
	if !next.ok || next.sc.Principal() != securityctx.User("svc") {
		t.Fatalf("authenticated path: security context as %v (held %t), want svc", next.sc.Principal(), next.ok)
	}
	if p, ok := next.sc.Parent(); ok {
		t.Errorf("authenticated request's security context has parent %q as %v, want none", p.ID(), p.Principal())
	}
}
