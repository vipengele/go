package httpserver_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"go.vipengele.org/httpserver"
)

const secret = "s3cr3t-token"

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
	a := httpserver.BearerToken(func() string { return secret })
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := a.Authenticate(authRequest(tt.header))
			if (err == nil) != tt.ok {
				t.Fatalf("Authenticate() = %v, want ok = %v", err, tt.ok)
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
	a := httpserver.BearerToken(func() string { return current.Load().(string) })

	if err := a.Authenticate(authRequest("Bearer old-token")); err != nil {
		t.Fatalf("old token before rotation: %v", err)
	}
	current.Store("new-token")
	if err := a.Authenticate(authRequest("Bearer old-token")); err == nil {
		t.Error("old token after rotation is accepted")
	}
	if err := a.Authenticate(authRequest("Bearer new-token")); err != nil {
		t.Errorf("new token after rotation: %v", err)
	}
}

func TestBearerTokenEmptyExpectedTokenRejectsEveryRequest(t *testing.T) {
	a := httpserver.BearerToken(func() string { return "" })
	for _, header := range []string{"", "Bearer ", "Bearer x"} {
		if err := a.Authenticate(authRequest(header)); err == nil {
			t.Errorf("Authenticate(%q) accepted with an empty expected token", header)
		}
	}
}

func TestBearerTokenNilFuncRejectsEveryRequest(t *testing.T) {
	a := httpserver.BearerToken(nil)
	if err := a.Authenticate(authRequest("Bearer " + secret)); err == nil {
		t.Error("Authenticate accepted with a nil token func")
	}
}

func TestBearerTokenChallenge(t *testing.T) {
	if got := httpserver.BearerToken(func() string { return secret }).Challenge(); got != "Bearer" {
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
		httpserver.BearerToken(func() string { return secret }),
		"/livez", "/probe/",
	)(ok)
	req := authRequest(header)
	req.URL.Path = urlPath
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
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
		httpserver.BearerToken(func() string { return secret }),
		"/livez", "/probe/",
	)(ok)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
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

func (challenging) Authenticate(*http.Request) error { return errors.New("no credentials") }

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
	rec := serveRejected(t, httpserver.BearerToken(func() string { return secret }), h)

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
	srv, err := b.Build()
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
