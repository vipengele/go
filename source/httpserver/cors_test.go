package httpserver

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"go.vipengele.org/commons/securityctx"
)

const corsOrigin = "https://app.example.com"

// countingAuth refuses every request and counts the calls.
type countingAuth struct{ calls int }

func (a *countingAuth) Authenticate(*http.Request) (securityctx.Principal, error) {
	a.calls++
	return securityctx.Principal{}, errors.New("no credentials")
}

func (a *countingAuth) Challenge() string { return "Bearer" }

func corsOptions() CORSOptions {
	return CORSOptions{
		Methods:       []string{http.MethodGet, http.MethodPut},
		Headers:       []string{"Content-Type", "X-Trace"},
		ExposeHeaders: []string{"X-Request-Id", "ETag"},
	}
}

// corsServe serves a request of method to the handler of srv with the headers given as name,
// value pairs.
func corsServe(srv *http.Server, method string, headers ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "/", nil)
	r.Host = "127.0.0.1"
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Add(headers[i], headers[i+1])
	}
	rec := httptest.NewRecorder()
	srv.Handler.ServeHTTP(rec, r)
	return rec
}

func preflight(srv *http.Server, origin, method, headers string) *httptest.ResponseRecorder {
	h := []string{"Origin", origin, "Access-Control-Request-Method", method}
	if headers != "" {
		h = append(h, "Access-Control-Request-Headers", headers)
	}
	return corsServe(srv, http.MethodOptions, h...)
}

func assertVary(t *testing.T, rec *httptest.ResponseRecorder, want ...string) {
	t.Helper()
	got := rec.Header().Values("Vary")
	for _, w := range want {
		if !slices.Contains(got, w) {
			t.Errorf("Vary = %q, want it to hold %q", got, w)
		}
	}
}

func assertNoHeader(t *testing.T, rec *httptest.ResponseRecorder, name string) {
	t.Helper()
	if v, ok := rec.Header()[name]; ok {
		t.Errorf("%s = %q, want it absent", name, v)
	}
}

func TestCORSPreflightFromAListedOriginSkipsAuthentication(t *testing.T) {
	auth := &countingAuth{}
	opts := corsOptions()
	opts.Credentials = true
	opts.MaxAge = 90 * time.Second
	srv := mustBuild(t, New(builderHandler()).AllowedOrigins(corsOrigin).CORS(opts).Authenticator(Static(auth)))

	rec := preflight(srv, corsOrigin, http.MethodPut, "content-type, x-trace")

	if rec.Code != http.StatusNoContent {
		t.Errorf("status = %d, want %d", rec.Code, http.StatusNoContent)
	}
	if auth.calls != 0 {
		t.Errorf("authenticator called %d times, want never", auth.calls)
	}
	for name, want := range map[string]string{
		"Access-Control-Allow-Origin":      corsOrigin,
		"Access-Control-Allow-Methods":     http.MethodPut,
		"Access-Control-Allow-Headers":     "Content-Type, X-Trace",
		"Access-Control-Allow-Credentials": "true",
		"Access-Control-Max-Age":           "90",
	} {
		if got := rec.Header().Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	assertVary(t, rec, "Origin", "Access-Control-Request-Method", "Access-Control-Request-Headers")
	if rec.Body.Len() != 0 {
		t.Errorf("body = %q, want none", rec.Body.String())
	}
}

func TestCORSPreflightFromAnUnlistedOriginIsRefusedByAllowOrigins(t *testing.T) {
	auth := &countingAuth{}
	srv := mustBuild(t, New(builderHandler()).AllowedOrigins(corsOrigin).CORS(corsOptions()).Authenticator(Static(auth)))

	rec := preflight(srv, "https://evil.example.com", http.MethodGet, "")

	if rec.Code != http.StatusForbidden {
		t.Errorf("status = %d, want %d", rec.Code, http.StatusForbidden)
	}
	if !strings.Contains(rec.Body.String(), string(CodeOriginNotAllowed)) {
		t.Errorf("body = %q, want the code %q", rec.Body.String(), CodeOriginNotAllowed)
	}
	for k := range rec.Header() {
		if strings.HasPrefix(k, "Access-Control-") {
			t.Errorf("response carries the CORS header %s", k)
		}
	}
	assertNoHeader(t, rec, "Vary")
	if auth.calls != 0 {
		t.Errorf("authenticator called %d times, want never", auth.calls)
	}
}

func TestCORSPreflightGrantsOnlyWhatIsListed(t *testing.T) {
	srv := mustBuild(t, New(builderHandler()).AllowedOrigins(corsOrigin).CORS(corsOptions()))

	for name, tt := range map[string]struct {
		method, headers          string
		wantMethods, wantHeaders string
	}{
		"listed method and headers":       {http.MethodGet, "X-TRACE", http.MethodGet, "X-Trace"},
		"unlisted method":                 {http.MethodDelete, "x-trace", "", "X-Trace"},
		"method in another case":          {"get", "", "", ""},
		"one unlisted header grants none": {http.MethodGet, "x-trace, authorization", http.MethodGet, ""},
		"no requested headers":            {http.MethodGet, "", http.MethodGet, ""},
		"empty names are skipped":         {http.MethodGet, " , x-trace,", http.MethodGet, "X-Trace"},
	} {
		t.Run(name, func(t *testing.T) {
			rec := preflight(srv, corsOrigin, tt.method, tt.headers)

			if rec.Code != http.StatusNoContent {
				t.Errorf("status = %d, want %d", rec.Code, http.StatusNoContent)
			}
			if got := rec.Header().Get("Access-Control-Allow-Methods"); got != tt.wantMethods {
				t.Errorf("Access-Control-Allow-Methods = %q, want %q", got, tt.wantMethods)
			}
			if tt.wantHeaders == "" {
				assertNoHeader(t, rec, "Access-Control-Allow-Headers")
			} else if got := rec.Header().Get("Access-Control-Allow-Headers"); got != tt.wantHeaders {
				t.Errorf("Access-Control-Allow-Headers = %q, want %q", got, tt.wantHeaders)
			}
		})
	}
}

func TestCORSSendsCredentialsAndMaxAgeOnlyWhenAsked(t *testing.T) {
	opts := corsOptions()
	opts.MaxAge = 500 * time.Millisecond
	srv := mustBuild(t, New(builderHandler()).AllowedOrigins(corsOrigin).CORS(opts))

	rec := preflight(srv, corsOrigin, http.MethodGet, "")
	assertNoHeader(t, rec, "Access-Control-Allow-Credentials")
	assertNoHeader(t, rec, "Access-Control-Max-Age")

	rec = corsServe(srv, http.MethodGet, "Origin", corsOrigin)
	assertNoHeader(t, rec, "Access-Control-Allow-Credentials")
}

func TestCORSSetsResponseHeadersAndPassesOtherRequests(t *testing.T) {
	auth := &countingAuth{}
	opts := corsOptions()
	opts.Credentials = true
	srv := mustBuild(t, New(builderHandler()).AllowedOrigins(corsOrigin).CORS(opts).Authenticator(Static(auth)))

	for name, method := range map[string]string{
		"GET":                                http.MethodGet,
		"OPTIONS without a requested method": http.MethodOptions,
	} {
		t.Run(name, func(t *testing.T) {
			before := auth.calls
			rec := corsServe(srv, method, "Origin", corsOrigin)

			if rec.Code != http.StatusUnauthorized {
				t.Errorf("status = %d, want the authenticator's %d", rec.Code, http.StatusUnauthorized)
			}
			if auth.calls != before+1 {
				t.Errorf("authenticator calls = %d, want %d", auth.calls, before+1)
			}
			for name, want := range map[string]string{
				"Access-Control-Allow-Origin":      corsOrigin,
				"Access-Control-Allow-Credentials": "true",
				"Access-Control-Expose-Headers":    "X-Request-Id, ETag",
			} {
				if got := rec.Header().Get(name); got != want {
					t.Errorf("%s = %q, want %q", name, got, want)
				}
			}
			assertNoHeader(t, rec, "Access-Control-Allow-Methods")
			assertVary(t, rec, "Origin")
		})
	}
}

func TestCORSPassesARequestWithoutOrigin(t *testing.T) {
	srv := mustBuild(t, New(builderHandler()).AllowedOrigins(corsOrigin).CORS(corsOptions()))

	rec := corsServe(srv, http.MethodOptions, "Access-Control-Request-Method", http.MethodGet)

	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want the handler's %d", rec.Code, http.StatusOK)
	}
	for k := range rec.Header() {
		if strings.HasPrefix(k, "Access-Control-") {
			t.Errorf("response carries the CORS header %s", k)
		}
	}
	assertVary(t, rec, "Origin")
}

func TestCORSPassesARequestWithoutASingleListedOriginToTheNextHandler(t *testing.T) {
	for name, origins := range map[string][]string{
		"no origin":       nil,
		"unlisted origin": {"https://other.example.com"},
		"two origins":     {corsOrigin, corsOrigin},
	} {
		t.Run(name, func(t *testing.T) {
			called := false
			h := cors([]string{corsOrigin}, corsOptions())(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				called = true
			}))
			r := httptest.NewRequest(http.MethodOptions, "/", nil)
			r.Header["Origin"] = origins
			r.Header.Set("Access-Control-Request-Method", http.MethodGet)

			h.ServeHTTP(httptest.NewRecorder(), r)

			if !called {
				t.Error("next handler not called")
			}
		})
	}
}

func TestGrantHeadersRefusesAListHoldingAnUnlistedName(t *testing.T) {
	allowed := []string{"Content-Type", "X-Trace"}
	if granted, ok := grantHeaders([]string{"x-trace, authorization"}, allowed); ok || granted != nil {
		t.Errorf("grantHeaders = %q, %v, want nil, false", granted, ok)
	}
	if granted, ok := grantHeaders([]string{"x-trace", "content-type"}, allowed); !ok || !slices.Equal(granted, []string{"X-Trace", "Content-Type"}) {
		t.Errorf("grantHeaders = %q, %v, want [X-Trace Content-Type], true", granted, ok)
	}
	if granted, ok := grantHeaders(nil, allowed); !ok || len(granted) != 0 {
		t.Errorf("grantHeaders(nil) = %q, %v, want empty, true", granted, ok)
	}
}

func TestCORSEchoesTheOriginAsSent(t *testing.T) {
	srv := mustBuild(t, New(builderHandler()).AllowedOrigins("HTTPS://App.Example.com").CORS(corsOptions()))

	rec := corsServe(srv, http.MethodGet, "Origin", corsOrigin)

	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != corsOrigin {
		t.Errorf("Access-Control-Allow-Origin = %q, want %q", got, corsOrigin)
	}
}

func TestCORSNeverAnswersAWildcard(t *testing.T) {
	h := cors([]string{"*", "null"}, corsOptions())(builderHandler())
	for _, origin := range []string{"*", "null"} {
		for _, method := range []string{http.MethodGet, http.MethodOptions} {
			r := httptest.NewRequest(method, "/", nil)
			r.Header.Set("Origin", origin)
			r.Header.Set("Access-Control-Request-Method", http.MethodGet)
			rec := httptest.NewRecorder()

			h.ServeHTTP(rec, r)

			assertNoHeader(t, rec, "Access-Control-Allow-Origin")
		}
	}
}

func TestBuildRefusesAnIncompleteCORSConfiguration(t *testing.T) {
	for name, configure := range map[string]func(*Builder) *Builder{
		"no allowed origin": func(b *Builder) *Builder { return b.CORS(corsOptions()) },
		"no allowed method": func(b *Builder) *Builder { return b.AllowedOrigins(corsOrigin).CORS(CORSOptions{}) },
		"wildcard origin":   func(b *Builder) *Builder { return b.AllowedOrigins(corsOrigin, "*").CORS(corsOptions()) },
		"negative max age": func(b *Builder) *Builder {
			return b.AllowedOrigins(corsOrigin).CORS(CORSOptions{Methods: []string{"GET"}, MaxAge: -time.Second})
		},
	} {
		t.Run(name, func(t *testing.T) {
			srv, err := configure(New(builderHandler())).Build(context.Background())
			if err == nil {
				t.Fatal("Build succeeded, want an error")
			}
			if srv != nil {
				t.Errorf("srv = %v, want nil", srv)
			}
		})
	}
}

func TestBuildChecksCORSOriginsSetAfterCORS(t *testing.T) {
	srv := mustBuild(t, New(builderHandler()).CORS(corsOptions()).AllowedOrigins(corsOrigin))

	rec := preflight(srv, corsOrigin, http.MethodGet, "")

	if rec.Code != http.StatusNoContent {
		t.Errorf("status = %d, want %d", rec.Code, http.StatusNoContent)
	}
}

func TestBuildWithoutCORSWritesNoCORSHeader(t *testing.T) {
	auth := &countingAuth{}
	srv := mustBuild(t, New(builderHandler()).AllowedOrigins(corsOrigin).Authenticator(Static(auth)))

	rec := preflight(srv, corsOrigin, http.MethodGet, "")

	if rec.Code != http.StatusUnauthorized {
		t.Errorf("status = %d, want %d", rec.Code, http.StatusUnauthorized)
	}
	if auth.calls != 1 {
		t.Errorf("authenticator calls = %d, want 1", auth.calls)
	}
	for k := range rec.Header() {
		if strings.HasPrefix(k, "Access-Control-") {
			t.Errorf("response carries the CORS header %s", k)
		}
	}
	assertNoHeader(t, rec, "Vary")
}

func TestCORSOptionsAreCopied(t *testing.T) {
	opts := corsOptions()
	b := New(builderHandler()).AllowedOrigins(corsOrigin).CORS(opts)
	opts.Methods[0] = http.MethodDelete

	rec := preflight(mustBuild(t, b), corsOrigin, http.MethodGet, "")

	if got := rec.Header().Get("Access-Control-Allow-Methods"); got != http.MethodGet {
		t.Errorf("Access-Control-Allow-Methods = %q, want %q", got, http.MethodGet)
	}
}
