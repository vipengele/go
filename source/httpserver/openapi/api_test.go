package openapi

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"

	"go.vipengele.org/httpserver"
	"go.vipengele.org/httpserver/health"
)

func none(context.Context, *Request[NoBody]) (*Response[NoBody], error) {
	return &Response[NoBody]{Status: http.StatusNoContent}, nil
}

type controller struct{}

func (controller) Operations() Operations { return Operations{GET("/a", none), POST("/a", none)} }

// buildProblems returns the places of the problems Build fails with.
func buildProblems(t *testing.T, b *httpserver.Builder) []string {
	t.Helper()
	_, err := b.Build(t.Context())
	var problems *ProblemsError
	if !errors.As(err, &problems) {
		t.Fatalf("Build = %v, want a *ProblemsError", err)
	}
	return places(problems.Problems)
}

func TestBuildListsEveryProblemTogether(t *testing.T) {
	api := apiOf(
		secured(`{"/a":{"get":{"security":[{}]},"put":{}},"/livez":{"get":{}}}`),
		apiDocument(`{"/b":{"post":{"requestBody":{"content":{"application/json":{"schema":{"type":"string","pattern":"("}}}}}}}`),
	).Controller(controller{}).Handle(GET("/a", none), GET("/livez", none), POST("/b", none), GET("/a/{x}", none))
	want := []string{
		"reserved_path 0 /paths/~1livez",
		"invalid_schema 1 /paths/~1b/post/requestBody/content/application~1json/schema",
		"unknown_operation -1 ",
		"duplicate_handler -1 ",
		"unknown_operation -1 ",
		"missing_handler 0 /paths/~1a/put",
		"missing_authenticator 0 /paths/~1a/get",
	}
	if got := buildProblems(t, httpserver.New(api)); !slices.Equal(got, want) {
		t.Errorf("problems = %q, want %q", got, want)
	}
}

func TestUnknownOperations(t *testing.T) {
	const x = `{"parameters":[{"name":"x","in":"path","required":true,"schema":{}}],"get":{}}`
	y := strings.ReplaceAll(x, `"x"`, `"y"`)
	tests := []struct {
		name      string
		documents []string
		want      []string
	}{
		{"another parameter name", []string{apiDocument(`{"/a/{y}":` + y + `}`)}, []string{"unknown_operation -1 ", "missing_handler 0 /paths/~1a~1{y}/get"}},
		{"no document", nil, []string{"unknown_operation -1 "}},
		{"a document did not load", []string{apiDocument(`{}`), `[]`}, []string{"invalid_document 1 "}},
		{"declared by a duplicate", []string{apiDocument(`{"/a/{y}":` + y + `}`), apiDocument(`{"/a/{x}":` + x + `}`)},
			[]string{"duplicate_operation 1 /paths/~1a~1{x}/get", "missing_handler 0 /paths/~1a~1{y}/get"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := buildProblems(t, httpserver.New(apiOf(test.documents...).Handle(GET("/a/{x}", none)))); !slices.Equal(got, test.want) {
				t.Errorf("problems = %q, want %q", got, test.want)
			}
		})
	}
}

func TestNilHandlersFailBuild(t *testing.T) {
	var unset Handler[NoBody, NoBody]
	var unsetCatchAll Handler[any, any]
	var unsetFunc http.HandlerFunc
	var calls int
	doc := apiDocument(`{"/a":{"get":{}}}`)
	declared := []string{"missing_handler 0 /paths/~1a/get"}
	registered := []string{"missing_handler -1 "}
	tests := map[string]struct {
		api  *API
		want []string
	}{
		"catch-all":              {apiOf(doc).CatchAll(unsetCatchAll), declared},
		"typed":                  {apiOf(doc).Handle(GET("/a", unset)), registered},
		"raw":                    {apiOf(doc).Handle(Raw("GET", "/a", nil)), registered},
		"raw function":           {apiOf(doc).Handle(Raw("GET", "/a", unsetFunc)), registered},
		"typed with a catch-all": {apiOf(doc).Handle(GET("/a", unset)).CatchAll(counting(&calls)), registered},
		"then another handler": {apiOf(doc).Handle(GET("/a", unset), GET("/a", none)),
			[]string{"missing_handler -1 ", "duplicate_handler -1 "}},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			if got := buildProblems(t, httpserver.New(test.api)); !slices.Equal(got, test.want) {
				t.Errorf("problems = %q, want %q", got, test.want)
			}
		})
	}
}

func TestSecuredOperationsNeedAnAuthenticator(t *testing.T) {
	for security, want := range map[string][]string{
		`[{"oauth":["a"]}]`: {"missing_authenticator 0 /paths/~1a/get"},
		`[{}]`:              {"missing_authenticator 0 /paths/~1a/get"},
	} {
		api := apiOf(secured(`{"/a":{"get":{"security":` + security + `}}}`)).Handle(GET("/a", none))
		if got := buildProblems(t, httpserver.New(api)); !slices.Equal(got, want) {
			t.Errorf("%s: problems = %q, want %q", security, got, want)
		}
	}
}

func TestEachBuildStandsAlone(t *testing.T) {
	api := apiOf(secured(`{"/a":{"get":{"security":[{"oauth":["a"]}],` + noContent + `}}}`)).Handle(GET("/a", none))
	withAuthentication, _ := serverOf(t, api, scoped("a"))
	if got := buildProblems(t, httpserver.New(api)); !slices.Equal(got, []string{"missing_authenticator 0 /paths/~1a/get"}) {
		t.Errorf("problems without authentication = %q", got)
	}
	api.Handle(GET("/a", none), GET("/late", none)).CatchAll(nil)
	for credentials, status := range map[bool]int{true: http.StatusNoContent, false: http.StatusUnauthorized} {
		if w := send(withAuthentication, "GET", "/a", credentials, nil); w.Code != status {
			t.Errorf("credentials %t = %d, want %d", credentials, w.Code, status)
		}
	}
	if w := send(withAuthentication, "GET", "/late", true, nil); w.Code != http.StatusNotFound {
		t.Errorf("an operation registered after Build = %d, want 404", w.Code)
	}
}

func TestAPIServedDirectlyRefusesEverything(t *testing.T) {
	var logs bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(before)

	api := apiOf(apiDocument(`{"/a":{"get":{` + noContent + `}}}`)).Handle(GET("/a", none))
	configured, _ := serverOf(t, api, nil)
	if w := send(configured, "GET", "/a", false, nil); w.Code != http.StatusNoContent {
		t.Fatalf("built server = %d", w.Code)
	}
	wrapped, err := httpserver.New(http.HandlerFunc(api.ServeHTTP)).Build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for name, h := range map[string]http.Handler{"alone": api, "behind a wrapper": wrapped.Handler} {
		for _, target := range []string{"/a", "/livez", "/none"} {
			logs.Reset()
			if w := send(h, "GET", target, true, nil); w.Code != http.StatusInternalServerError {
				t.Errorf("%s: GET %s = %d, want 500", name, target, w.Code)
			}
			if !strings.Contains(logs.String(), "the API is not configured") {
				t.Errorf("%s: GET %s logged %q", name, target, logs.String())
			}
		}
	}
}

func TestHealth(t *testing.T) {
	h := health.New()
	if err := h.Add("store", func(context.Context) error { return errors.New("down") }, health.Readiness); err != nil {
		t.Fatal(err)
	}
	server, _ := serverOf(t, apiOf().Health(h), scoped())
	for target, status := range map[string]int{"/livez": http.StatusOK, "/readyz": http.StatusServiceUnavailable, "/status": http.StatusUnauthorized} {
		if w := send(server, "GET", target, false, nil); w.Code != status {
			t.Errorf("GET %s = %d, want %d", target, w.Code, status)
		}
	}
}

func TestCatchAllServesOnlyWhatHasNoHandler(t *testing.T) {
	var calls int
	doc := secured(`{"/a":{"get":{` + noContent + `},"put":{` + noContent + `},"delete":{"security":[{"oauth":["a"]}],` + noContent + `}}}`)
	h, _ := serverOf(t, apiOf(doc).Handle(GET("/a", none)).CatchAll(counting(&calls)), scoped())
	for _, step := range []struct {
		method        string
		credentials   bool
		status, calls int
	}{
		{"GET", false, 204, 0}, {"PUT", false, 204, 1}, {"DELETE", false, 401, 1}, {"DELETE", true, 403, 1},
	} {
		if w := send(h, step.method, "/a", step.credentials, nil); w.Code != step.status || calls != step.calls {
			t.Errorf("%s = %d after %d calls, want %d after %d", step.method, w.Code, calls, step.status, step.calls)
		}
	}
}
