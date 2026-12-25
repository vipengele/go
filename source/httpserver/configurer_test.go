package httpserver_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"go.vipengele.org/commons/logging"
	"go.vipengele.org/commons/securityctx"
	"go.vipengele.org/httpserver"
)

// configuring is a ServerConfigurer that is its own func. Serving it directly fails the request,
// since a server serves the Handler of the HandlerConfig.
type configuring func(context.Context, httpserver.ServerInfo) (httpserver.HandlerConfig, error)

func (configuring) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusNotImplemented)
}

func (f configuring) ConfigureServer(ctx context.Context, info httpserver.ServerInfo) (httpserver.HandlerConfig, error) {
	return f(ctx, info)
}

// returning is a ServerConfigurer that returns config for every server.
func returning(config httpserver.HandlerConfig) configuring {
	return func(context.Context, httpserver.ServerInfo) (httpserver.HandlerConfig, error) {
		return config, nil
	}
}

// openTo is a predicate that opens the requests whose path, as the client escaped it, is one of paths.
func openTo(paths ...string) func(*http.Request) bool {
	return func(r *http.Request) bool { return slices.Contains(paths, r.URL.EscapedPath()) }
}

func secretToken() string { return "secret" }

// bindingPaths is a factory of a bearer authenticator that opens paths through its Binding.
func bindingPaths(paths ...string) func(*httpserver.Binding) httpserver.Authenticator {
	return func(b *httpserver.Binding) httpserver.Authenticator {
		b.UnauthenticatedPaths(paths...)
		return httpserver.BearerToken(secretToken, securityctx.User("alice"))
	}
}

func buildServer(t *testing.T, b *httpserver.Builder) *http.Server {
	t.Helper()
	srv, err := b.Build(context.Background())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	return srv
}

// serveWith serves srv one request with the headers given as name, value pairs.
func serveWith(srv *http.Server, method, target string, headers ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, nil)
	r.Host = "127.0.0.1"
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	rec := httptest.NewRecorder()
	srv.Handler.ServeHTTP(rec, r)
	return rec
}

func TestPredicateOpensARequestWithNoSecurityContext(t *testing.T) {
	for _, target := range []string{"/open", "/a%2Fb", "/x/../open"} {
		for name, headers := range map[string][]string{
			"no credentials":      nil,
			"valid credentials":   {"Authorization", "Bearer secret"},
			"invalid credentials": {"Authorization", "Bearer wrong"},
		} {
			t.Run(target+" "+name, func(t *testing.T) {
				next := &securityRecorder{}
				srv := buildServer(t, httpserver.New(returning(httpserver.HandlerConfig{
					Handler: next, Unauthenticated: openTo(target),
				})).Authenticator(bindingPaths()))

				rec := serveWith(srv, http.MethodGet, target, headers...)

				if rec.Code != http.StatusOK || !next.called {
					t.Fatalf("got %d, handler called %t, want the handler's 200", rec.Code, next.called)
				}
				if next.ok {
					t.Errorf("handler holds security context %q, want none", next.sc.ID())
				}
			})
		}
	}
}

func TestPredicateAloneDecidesWhateverPathsAreListed(t *testing.T) {
	next := &securityRecorder{}
	srv := buildServer(t, httpserver.New(returning(httpserver.HandlerConfig{
		Handler: next, Unauthenticated: openTo("/open"),
	})).UnauthenticatedPaths("/builder", "/below/").Authenticator(bindingPaths("/binding")))

	for _, target := range []string{"/builder", "/below/x", "/binding", "/other"} {
		if rec := serveWith(srv, http.MethodGet, target); rec.Code != http.StatusUnauthorized {
			t.Errorf("GET %s = %d, want 401", target, rec.Code)
		}
	}
	if next.called {
		t.Error("the handler ran for a request without credentials")
	}

	rec := serveWith(srv, http.MethodGet, "/builder", "Authorization", "Bearer secret")
	if rec.Code != http.StatusOK || !next.ok || next.sc.Principal() != securityctx.User("alice") {
		t.Errorf("with credentials got %d, security context held %t, want 200 as alice", rec.Code, next.ok)
	}
}

func TestBuildWarnsOnceOfPathsThePredicateIgnores(t *testing.T) {
	for name, tc := range map[string]struct {
		predicate     func(*http.Request) bool
		authenticated bool
		listed        bool
		warnings      int
	}{
		"predicate and listed paths": {openTo("/open"), true, true, 1},
		"no listed paths":            {openTo("/open"), true, false, 0},
		"nil predicate":              {nil, true, true, 0},
		"no authenticator":           {openTo("/open"), false, true, 0},
	} {
		t.Run(name, func(t *testing.T) {
			logger, logs := testLogger()
			b := httpserver.New(returning(httpserver.HandlerConfig{
				Handler: okHandler(), Unauthenticated: tc.predicate,
			})).Addr("127.0.0.1:0").Logger(logger)
			var builderPaths, boundPaths []string
			if tc.listed {
				builderPaths, boundPaths = []string{"/builder"}, []string{"/binding"}
			}
			b.UnauthenticatedPaths(builderPaths...)
			if tc.authenticated {
				b.Authenticator(bindingPaths(boundPaths...))
			}

			buildServer(t, b)

			out := logs.String()
			if got := strings.Count(out, "level=WARN"); got != tc.warnings {
				t.Fatalf("logged %d warnings, want %d: %q", got, tc.warnings, out)
			}
			if tc.warnings > 0 && !strings.Contains(out, `paths="[/builder /binding]"`) {
				t.Errorf("logged %q, want both listed paths", out)
			}
		})
	}
}

func TestNilPredicateLeavesTheListedPathsInCharge(t *testing.T) {
	srv := buildServer(t, httpserver.New(returning(httpserver.HandlerConfig{Handler: okHandler()})).
		UnauthenticatedPaths("/builder").Authenticator(bindingPaths("/binding")))

	for target, want := range map[string]int{
		"/builder":      http.StatusOK,
		"/binding":      http.StatusOK,
		"/other":        http.StatusUnauthorized,
		"/x/../builder": http.StatusUnauthorized,
	} {
		if rec := serveWith(srv, http.MethodGet, target); rec.Code != want {
			t.Errorf("GET %s = %d, want %d", target, rec.Code, want)
		}
	}
}

func TestPanickingPredicateRefusesTheRequest(t *testing.T) {
	next := &securityRecorder{}
	srv := buildServer(t, httpserver.New(returning(httpserver.HandlerConfig{
		Handler: next, Unauthenticated: func(*http.Request) bool { panic("boom") },
	})).Authenticator(bindingPaths()))

	rec := serveWith(srv, http.MethodGet, "/x", "Authorization", "Bearer secret")

	assertEnvelope(t, rec, http.StatusInternalServerError, "internal_error")
	if next.called {
		t.Error("the handler ran after the predicate panicked")
	}
}

func TestPredicateIsCalledOnlyWhereAuthenticationRuns(t *testing.T) {
	const origin = "https://app.example.com"
	for name, tc := range map[string]struct {
		authenticated bool
		method        string
		target        string
		headers       []string
		status        int
		calls         int
	}{
		"authenticated server":    {true, http.MethodGet, "/x", nil, http.StatusOK, 1},
		"no authenticator":        {false, http.MethodGet, "/x", nil, http.StatusOK, 0},
		"refused host":            {true, http.MethodGet, "http://evil.example/x", nil, http.StatusMisdirectedRequest, 0},
		"refused origin":          {true, http.MethodGet, "/x", []string{"Origin", "https://evil.example"}, http.StatusForbidden, 0},
		"answered CORS preflight": {true, http.MethodOptions, "/x", []string{"Origin", origin, "Access-Control-Request-Method", http.MethodGet}, http.StatusNoContent, 0},
	} {
		t.Run(name, func(t *testing.T) {
			calls := 0
			b := httpserver.New(returning(httpserver.HandlerConfig{
				Handler:         okHandler(),
				Unauthenticated: func(*http.Request) bool { calls++; return true },
			})).AllowedOrigins(origin).CORS(httpserver.CORSOptions{Methods: []string{http.MethodGet}})
			if tc.authenticated {
				b.Authenticator(bindingPaths())
			}
			srv := buildServer(t, b)

			r := httptest.NewRequest(tc.method, tc.target, nil)
			if strings.HasPrefix(tc.target, "/") {
				r.Host = "127.0.0.1"
			}
			for i := 0; i+1 < len(tc.headers); i += 2 {
				r.Header.Set(tc.headers[i], tc.headers[i+1])
			}
			rec := httptest.NewRecorder()
			srv.Handler.ServeHTTP(rec, r)

			if rec.Code != tc.status {
				t.Errorf("status = %d, want %d", rec.Code, tc.status)
			}
			if calls != tc.calls {
				t.Errorf("predicate called %d times, want %d", calls, tc.calls)
			}
		})
	}
}

func TestConfigureServerFailuresFailBuild(t *testing.T) {
	refused := errors.New("refused")
	_, nilHandlerErr := httpserver.New(okHandler()).ErrorHandler(nil).Build(context.Background())
	for name, tc := range map[string]struct {
		handler configuring
		want    error
	}{
		"an error": {func(context.Context, httpserver.ServerInfo) (httpserver.HandlerConfig, error) {
			return httpserver.HandlerConfig{Handler: okHandler()}, refused
		}, refused},
		"a nil handler": {returning(httpserver.HandlerConfig{}), httpserver.ErrNilHandler},
		"a nil error handler": {returning(httpserver.HandlerConfig{
			Handler:       okHandler(),
			ErrorHandlers: []httpserver.ErrorHandler{answering(0, http.StatusGone, "gone"), nil},
		}), nilHandlerErr},
	} {
		t.Run(name, func(t *testing.T) {
			srv, err := httpserver.New(tc.handler).Build(context.Background())
			if !errors.Is(err, tc.want) || srv != nil {
				t.Errorf("Build = %v, %v, want no server and an error matching %v", srv, err, tc.want)
			}
		})
	}
}

func TestConfigureServerPanicPropagatesOutOfBuild(t *testing.T) {
	defer func() {
		if v := recover(); v != "boom" {
			t.Errorf("recovered %v, want boom", v)
		}
	}()
	_, _ = httpserver.New(configuring(func(context.Context, httpserver.ServerInfo) (httpserver.HandlerConfig, error) {
		panic("boom")
	})).Build(context.Background())
	t.Error("Build returned, want a panic")
}

func TestConfigureServerRunsOncePerBuildAfterTheFactory(t *testing.T) {
	type key struct{}
	ctx := context.WithValue(context.Background(), key{}, "build")
	var steps []string
	inner := configuring(func(context.Context, httpserver.ServerInfo) (httpserver.HandlerConfig, error) {
		steps = append(steps, "inner")
		return httpserver.HandlerConfig{Handler: okHandler()}, nil
	})
	b := httpserver.New(configuring(func(got context.Context, _ httpserver.ServerInfo) (httpserver.HandlerConfig, error) {
		if got.Value(key{}) != "build" {
			t.Error("ConfigureServer was not given Build's context")
		}
		steps = append(steps, "configure")
		return httpserver.HandlerConfig{Handler: inner}, nil
	})).Authenticator(func(*httpserver.Binding) httpserver.Authenticator {
		steps = append(steps, "factory")
		return allowAll{}
	})

	for range 2 {
		srv, err := b.Build(ctx)
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		if rec := serveWith(srv, http.MethodGet, "/x"); rec.Code != http.StatusNotImplemented {
			t.Errorf("status = %d, want the returned handler's own 501", rec.Code)
		}
	}

	if want := []string{"factory", "configure", "factory", "configure"}; !slices.Equal(steps, want) {
		t.Errorf("steps = %v, want %v", steps, want)
	}
}

func TestConfigureServerIsNotCalledWhenAnotherCheckFails(t *testing.T) {
	for name, fail := range map[string]func(*httpserver.Builder){
		"recorded error":    func(b *httpserver.Builder) { b.MaxBodyBytes(0) },
		"incomplete CORS":   func(b *httpserver.Builder) { b.CORS(httpserver.CORSOptions{}) },
		"nil authenticator": func(b *httpserver.Builder) { b.Authenticator(httpserver.Static(nil)) },
	} {
		t.Run(name, func(t *testing.T) {
			b := httpserver.New(configuring(func(context.Context, httpserver.ServerInfo) (httpserver.HandlerConfig, error) {
				t.Error("ConfigureServer was called")
				return httpserver.HandlerConfig{Handler: okHandler()}, nil
			}))
			fail(b)
			if _, err := b.Build(context.Background()); err == nil {
				t.Error("Build succeeded, want an error")
			}
		})
	}
}

func TestServerInfoDescribesTheServer(t *testing.T) {
	var info httpserver.ServerInfo
	handler := configuring(func(_ context.Context, got httpserver.ServerInfo) (httpserver.HandlerConfig, error) {
		info = got
		return httpserver.HandlerConfig{Handler: okHandler()}, nil
	})

	buildServer(t, httpserver.New(handler))
	if info.Authenticated {
		t.Error("Authenticated = true without an authenticator")
	}
	if info.Logger == nil {
		t.Error("Logger = nil when none was set")
	}

	logger := logging.Discard()
	buildServer(t, httpserver.New(handler).Logger(logger).Authenticator(bindingPaths()))
	if !info.Authenticated {
		t.Error("Authenticated = false with an authenticator")
	}
	if info.Logger != logger {
		t.Error("Logger is not the one the Builder was given")
	}
}

func TestConfiguredErrorHandlersComeBetweenTheBuildersAndTheAuthenticatorsOnATie(t *testing.T) {
	var tried []string
	declining := func(name string) testHandler {
		return testHandler{handles: func(*http.Request, *httpserver.Rejection) bool {
			tried = append(tried, name)
			return false
		}}
	}

	serveBuilt(t, httpserver.New(returning(httpserver.HandlerConfig{
		Handler:       rejecting(notFound()),
		ErrorHandlers: []httpserver.ErrorHandler{declining("handler 1"), declining("handler 2")},
	})).Authenticator(func(b *httpserver.Binding) httpserver.Authenticator {
		b.ErrorHandler(declining("authenticator"))
		return allowAll{}
	}).ErrorHandler(declining("builder")))

	if want := []string{"builder", "handler 1", "handler 2", "authenticator"}; !slices.Equal(tried, want) {
		t.Errorf("tried = %v, want %v", tried, want)
	}
}

func TestOneConfigurerServesTwoServersWithDifferentAuthentication(t *testing.T) {
	handler := configuring(func(_ context.Context, info httpserver.ServerInfo) (httpserver.HandlerConfig, error) {
		body := "anonymous"
		if info.Authenticated {
			body = "authenticated"
		}
		return httpserver.HandlerConfig{
			Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(body))
			}),
			Unauthenticated: openTo("/open"),
		}, nil
	})
	secured := buildServer(t, httpserver.New(handler).Authenticator(bindingPaths()))
	plain := buildServer(t, httpserver.New(handler))

	if rec := serveWith(secured, http.MethodGet, "/x"); rec.Code != http.StatusUnauthorized {
		t.Errorf("secured server GET /x = %d, want 401", rec.Code)
	}
	if rec := serveWith(secured, http.MethodGet, "/open"); rec.Body.String() != "authenticated" {
		t.Errorf("secured server GET /open = %d %q, want its own handler", rec.Code, rec.Body)
	}
	if rec := serveWith(plain, http.MethodGet, "/x"); rec.Body.String() != "anonymous" {
		t.Errorf("plain server GET /x = %d %q, want its own handler", rec.Code, rec.Body)
	}
}

func TestAWrapperHidesTheConfigurer(t *testing.T) {
	wrapped := struct{ http.Handler }{returning(httpserver.HandlerConfig{
		Handler: okHandler(), Unauthenticated: openTo("/open"),
	})}
	srv := buildServer(t, httpserver.New(wrapped).UnauthenticatedPaths("/listed").Authenticator(bindingPaths()))

	if rec := serveWith(srv, http.MethodGet, "/open"); rec.Code != http.StatusUnauthorized {
		t.Errorf("GET /open = %d, want 401", rec.Code)
	}
	if rec := serveWith(srv, http.MethodGet, "/listed"); rec.Code != http.StatusNotImplemented {
		t.Errorf("GET /listed = %d, want the wrapped handler's own 501", rec.Code)
	}
}

// rewrapping forwards ConfigureServer and puts its middleware around the Handler returned.
type rewrapping struct {
	httpserver.ServerConfigurer
	middleware func(http.Handler) http.Handler
}

func (w rewrapping) ConfigureServer(ctx context.Context, info httpserver.ServerInfo) (httpserver.HandlerConfig, error) {
	config, err := w.ServerConfigurer.ConfigureServer(ctx, info)
	if err != nil {
		return config, err
	}
	config.Handler = w.middleware(config.Handler)
	return config, nil
}

func TestAForwardingWrapperRunsItsMiddlewareAroundTheReturnedHandler(t *testing.T) {
	forbid := func(http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
		})
	}
	wrapped := rewrapping{returning(httpserver.HandlerConfig{Handler: okHandler()}), forbid}
	srv := buildServer(t, httpserver.New(wrapped))

	if rec := serveWith(srv, http.MethodGet, "/x"); rec.Code != http.StatusForbidden {
		t.Errorf("GET /x = %d, want the wrapper's 403", rec.Code)
	}
}
