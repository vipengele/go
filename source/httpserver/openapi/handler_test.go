package openapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"go.vipengele.org/commons/logging"
	"go.vipengele.org/commons/logging/logtest"
	"go.vipengele.org/commons/securityctx"
	"go.vipengele.org/httpserver"
)

// authorize is an Authorizer.
type authorize func(context.Context, securityctx.Principal, *Declaration) (bool, error)

func (f authorize) Authorize(ctx context.Context, caller securityctx.Principal, op *Declaration) (bool, error) {
	return f(ctx, caller, op)
}

func allow(context.Context, securityctx.Principal, *Declaration) (bool, error) { return true, nil }

func alice() securityctx.Principal { return securityctx.User("alice") }

// authenticator authenticates each request with an Authorization header as its principal.
type authenticator struct{ principal securityctx.Principal }

func (authenticator) Challenge() string { return "Test" }

func (a authenticator) Authenticate(r *http.Request) (securityctx.Principal, error) {
	if r.Header.Get("Authorization") == "" {
		return nil, errors.New("no credentials")
	}
	return a.principal, nil
}

// secured is a document whose operations have the scheme "oauth" and its scopes a, b and c.
func secured(paths string) string {
	return document(`"components":{"securitySchemes":{
		"oauth":{"type":"oauth2","flows":{"clientCredentials":{"tokenUrl":"https://example.com","scopes":{"a":"","b":"","c":""}}}},
		"key":{"type":"apiKey","in":"header","name":"K"}}},"paths":` + paths)
}

// apiOf returns the API of documents, whose schemas need no bounds.
func apiOf(documents ...string) *API {
	data := make([][]byte, len(documents))
	for i, text := range documents {
		data[i] = []byte(text)
	}
	return New(data...).AllowUnboundedSchemas()
}

// serverOf builds api, behind an authenticator when principal is not nil, and records its log.
func serverOf(t *testing.T, api *API, principal securityctx.Principal) (http.Handler, *logtest.Recorder) {
	t.Helper()
	logs := logtest.New()
	b := httpserver.New(api).Addr("127.0.0.1:0").Logger(logging.Wrap(logs, logging.HandlerOptions{}))
	if principal != nil {
		b.Authenticator(httpserver.Static(authenticator{principal}))
	}
	srv, err := b.Build(t.Context())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	return srv.Handler, logs
}

// send serves one request, authenticated when credentials is set.
func send(h http.Handler, method, target string, credentials bool, body io.Reader, headers ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, body)
	r.Host = "127.0.0.1"
	if credentials {
		r.Header.Set("Authorization", "any")
	}
	for i := 0; i < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func wantProblem(t *testing.T, w *httptest.ResponseRecorder, status int, code httpserver.Code) {
	t.Helper()
	if w.Code != status || w.Header().Get("Content-Type") != "application/problem+json" ||
		!strings.Contains(w.Body.String(), fmt.Sprintf(`"code":%q`, code)) {
		t.Errorf("answer = %d %s %s, want a %d %s problem", w.Code, w.Header(), w.Body, status, code)
	}
}

// unread is a request body that records whether it is read.
type unread struct{ read bool }

func (u *unread) Read([]byte) (int, error) {
	u.read = true
	return 0, io.EOF
}

// counting serves 204 and counts its calls.
func counting(calls *int) Handler[any, any] {
	return func(context.Context, *Request[any]) (*Response[any], error) {
		*calls++
		return &Response[any]{Status: http.StatusNoContent}, nil
	}
}

const noContent = `"responses":{"204":{"description":"none"}}`

// member is a Principal of the application's own type.
type member struct {
	securityctx.Principal
	scopes []string
}

func TestAuthorizerDecidesBeforeTheBodyIsRead(t *testing.T) {
	doc := secured(`{"/a":{"post":{"operationId":"postA","security":[{"oauth":["a"]},{"key":[]}],
		"requestBody":{"content":{"application/json":{}}},` + noContent + `}}}`)
	caller := member{alice(), []string{"a"}}
	for _, test := range []struct {
		name    string
		allowed bool
		err     error
		status  int
		code    httpserver.Code
	}{
		{"allowed", true, nil, 204, ""},
		{"refused", false, nil, 403, httpserver.CodeUnauthorized},
		{"error and no", false, errors.New("store is down"), 500, httpserver.CodeInternal},
		{"error and yes", true, errors.New("store is down"), 500, httpserver.CodeInternal},
	} {
		t.Run(test.name, func(t *testing.T) {
			var calls, asked int
			body := &unread{}
			api := apiOf(doc).CatchAll(counting(&calls)).Authorizer(authorize(
				func(ctx context.Context, p securityctx.Principal, op *Declaration) (bool, error) {
					asked++
					if current, ok := securityctx.From(ctx); !ok || !reflect.DeepEqual(current.Principal(), p) {
						t.Error("the context does not name the caller")
					}
					if !reflect.DeepEqual(p, caller) {
						t.Errorf("caller = %#v, want the value of the authenticator, %#v", p, caller)
					}
					want := &Declaration{ID: "postA", Method: "POST", Path: "/a",
						Security: []map[string][]string{{"oauth": {"a"}}, {"key": {}}}}
					if !reflect.DeepEqual(op, want) {
						t.Errorf("operation = %+v, want %+v", op, want)
					}
					if body.read {
						t.Error("the body is read before the authorizer is asked")
					}
					return test.allowed, test.err
				}))
			h, logs := serverOf(t, api, caller)
			w := send(h, http.MethodPost, "/a", true, body, "Content-Type", "application/json")
			if asked != 1 {
				t.Errorf("asked %d times, want once", asked)
			}
			if test.status == http.StatusNoContent {
				if w.Code != test.status || calls != 1 {
					t.Errorf("answer = %d after %d calls, want 204 after 1", w.Code, calls)
				}
				return
			}
			wantProblem(t, w, test.status, test.code)
			if body.read || calls != 0 {
				t.Errorf("body read %t, handler calls %d, want neither", body.read, calls)
			}
			if test.err == nil {
				logs.RequireNone(t, slog.LevelError)
				return
			}
			logs.RequireRecord(t, slog.LevelError, "openapi: authorization not determined",
				map[string]any{"error": "store is down", "method": "POST", "path": "/a", "operation_id": "postA"})
		})
	}
}

func TestSecuredOperationsWithoutAnAuthenticatorOrAuthorizerAreUnauthorized(t *testing.T) {
	const warning = "openapi: every request to a secured operation is answered 401: the server needs an authenticator and an authorizer"
	for _, security := range []string{`[{"oauth":["a"]}]`, `[{}]`} {
		doc := secured(`{"/a":{"post":{"security":` + security + `,` + noContent + `},"get":{` + noContent + `}}}`)
		for name, server := range map[string]struct {
			principal  securityctx.Principal
			authorizer Authorizer
		}{
			"neither": {}, "no authenticator": {nil, authorize(allow)}, "no authorizer": {alice(), nil},
		} {
			t.Run(name+" "+security, func(t *testing.T) {
				var calls int
				h, logs := serverOf(t, apiOf(doc).CatchAll(counting(&calls)).Authorizer(server.authorizer), server.principal)
				logs.RequireRecord(t, slog.LevelWarn, warning, nil)
				body := &unread{}
				wantProblem(t, send(h, "POST", "/a", true, body), http.StatusUnauthorized, httpserver.CodeUnauthenticated)
				if body.read || calls != 0 {
					t.Errorf("body read %t, handler calls %d, want neither", body.read, calls)
				}
				if w := send(h, "GET", "/a", false, nil); w.Code != http.StatusNoContent {
					t.Errorf("open operation = %d, want 204", w.Code)
				}
			})
		}
	}

	open := apiOf(apiDocument(`{"/a":{"get":{` + noContent + `}}}`)).CatchAll(counting(new(int)))
	_, logs := serverOf(t, open, nil)
	logs.RequireNone(t, slog.LevelWarn)
	complete := apiOf(secured(`{"/a":{"get":{"security":[{}],` + noContent + `}}}`)).CatchAll(counting(new(int)))
	_, logs = serverOf(t, complete.Authorizer(authorize(allow)), alice())
	logs.RequireNone(t, slog.LevelWarn)
}

// zeroSecurity is a context holding the zero SecurityContext, whose Principal is nil.
type zeroSecurity struct{ context.Context }

func (c zeroSecurity) Value(key any) any {
	if fmt.Sprintf("%T", key) == "securityctx.ctxKey" {
		return securityctx.SecurityContext{}
	}
	return c.Context.Value(key)
}

func TestSecuredOperationWithoutAPrincipalIsUnauthorized(t *testing.T) {
	if current, ok := securityctx.From(zeroSecurity{t.Context()}); !ok || current.Principal() != nil {
		t.Fatal("zeroSecurity does not hold a security context without a principal")
	}
	for name, ctx := range map[string]context.Context{"no security context": t.Context(), "nil principal": zeroSecurity{t.Context()}} {
		for _, security := range []string{`[{"oauth":["a"]}]`, `[{}]`} {
			t.Run(name+" "+security, func(t *testing.T) {
				var calls int
				logs := logtest.New()
				config, err := apiOf(secured(`{"/a":{"post":{"security":`+security+`,`+noContent+`}}}`)).CatchAll(counting(&calls)).
					Authorizer(authorize(allow)).ConfigureServer(t.Context(), httpserver.ServerInfo{Authenticated: true, Logger: logging.Wrap(logs, logging.HandlerOptions{})})
				if err != nil {
					t.Fatal(err)
				}
				body := &unread{}
				w := httptest.NewRecorder()
				config.Handler.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodPost, "/a", body))
				if w.Code != http.StatusUnauthorized || body.read || calls != 0 {
					t.Errorf("answer = %d, body read %t, handler calls %d, want 401 and neither", w.Code, body.read, calls)
				}
			})
		}
	}
}

// routed declares an open operation inside a secured API.
func routed() string {
	const id = `"parameters":[{"name":"id","in":"path","required":true,"schema":{"type":"string"}}],`
	return secured(`{
		"/secret/{id}":{` + id + `"get":{"security":[{"oauth":["a"]}],` + noContent + `}},
		"/open/{id}":{` + id + `"get":{` + noContent + `},"put":{"security":[{}],` + noContent + `}}}`)
}

func TestOnlyOpenOperationsAndProbesSkipAuthentication(t *testing.T) {
	tests := []struct {
		method, target        string
		without, with, called int // the statuses without and with credentials, and the calls of both
	}{
		{"GET", "/open/1", 204, 204, 2},
		{"HEAD", "/open/1", 204, 204, 2},
		{"GET", "/open/a%2Fb", 204, 204, 2},
		{"GET", "/open/..", 204, 204, 2},
		{"PUT", "/open/1", 401, 204, 1},
		{"POST", "/open/1", 401, 405, 0},
		{"GET", "/open/1/", 401, 404, 0},
		{"GET", "//open/1", 401, 404, 0},
		{"GET", "/secret/1", 401, 204, 1},
		{"HEAD", "/secret/1", 401, 204, 1},
		{"GET", "/secret/a%2Fb", 401, 204, 1},
		{"GET", "/secret%2F1", 401, 404, 0},
		{"GET", "/secret/1/", 401, 404, 0},
		{"GET", "/open/../secret/1", 401, 404, 0},
		{"DELETE", "/secret/1", 401, 405, 0},
		{"GET", "/none", 401, 404, 0},
		{"OPTIONS", "*", 401, 404, 0},
		{"GET", "/status", 401, 404, 0},
		{"GET", "/livez/", 401, 404, 0},
		{"GET", "/%6Civez", 401, 404, 0},
		{"GET", "/livez", 200, 200, 0},
		{"HEAD", "/readyz", 200, 200, 0},
		{"POST", "/livez", 405, 405, 0},
	}
	for _, test := range tests {
		t.Run(test.method+" "+test.target, func(t *testing.T) {
			var calls int
			h, _ := serverOf(t, apiOf(routed()).CatchAll(counting(&calls)).Authorizer(authorize(allow)), alice())
			if w := send(h, test.method, test.target, false, nil); w.Code != test.without {
				t.Errorf("without credentials = %d, want %d", w.Code, test.without)
			}
			if test.without == http.StatusUnauthorized && calls != 0 {
				t.Error("a caller without credentials reached the handler")
			}
			if w := send(h, test.method, test.target, true, nil); w.Code != test.with {
				t.Errorf("with credentials = %d, want %d", w.Code, test.with)
			}
			if calls != test.called {
				t.Errorf("handler calls = %d, want %d", calls, test.called)
			}
		})
	}
}

func TestListedUnauthenticatedPathsOpenNothing(t *testing.T) {
	var calls int
	srv, err := httpserver.New(apiOf(routed()).CatchAll(counting(&calls)).Authorizer(authorize(allow))).
		UnauthenticatedPaths("/secret/", "/none").Authenticator(httpserver.Static(authenticator{alice()})).Build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"/secret/1", "/none"} {
		wantProblem(t, send(srv.Handler, "GET", target, false, nil), http.StatusUnauthorized, httpserver.CodeUnauthenticated)
	}
	if calls != 0 {
		t.Error("a caller without credentials reached the handler")
	}
}

func TestUndeclaredRequestsAreRefused(t *testing.T) {
	var calls int
	h, _ := serverOf(t, apiOf(routed()).CatchAll(counting(&calls)).Authorizer(authorize(allow)), alice())
	wantProblem(t, send(h, "GET", "/none", true, nil), http.StatusNotFound, httpserver.CodeNotFound)
	w := send(h, "POST", "/secret/1", true, nil)
	wantProblem(t, w, http.StatusMethodNotAllowed, httpserver.CodeMethodNotAllowed)
	if allow := w.Header().Get("Allow"); allow != "GET, HEAD" {
		t.Errorf("Allow = %q", allow)
	}
	wantProblem(t, send(h, "GET", "/secret/1?x=1", true, nil), http.StatusBadRequest, httpserver.CodeBadRequest)
	if calls != 0 {
		t.Errorf("handler calls = %d, want 0", calls)
	}
}

const integerAnswer = `"responses":{"200":{"description":"ok","content":{"application/json":{"schema":{
	"type":"object","additionalProperties":{"type":"integer"}}},"text/plain":{}}}}`

func TestHeadIsServedAsGetWithoutItsBody(t *testing.T) {
	doc := apiDocument(`{"/a":{"get":{` + integerAnswer + `}}}`)
	var methods []string
	answer := `{"n":1}`
	h, _ := serverOf(t, apiOf(doc).Handle(Raw("GET", "/a", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		methods = append(methods, r.Method, RequestFrom(r.Context()).Operation.Method)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, answer)
	}))), nil)

	r := httptest.NewRequest(http.MethodHead, "/a", nil)
	r.Host = "127.0.0.1"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK || w.Body.Len() != 0 || w.Header().Get("Content-Length") != "7" {
		t.Errorf("answer = %d %v %q, want the headers of the GET and no body", w.Code, w.Header(), w.Body)
	}
	if !slices.Equal(methods, []string{"GET", "GET"}) || r.Method != http.MethodHead {
		t.Errorf("handler saw %q and the request is now %s", methods, r.Method)
	}

	answer = `{"n":"s"}`
	if w := send(h, http.MethodHead, "/a", false, nil); w.Code != http.StatusInternalServerError {
		t.Errorf("HEAD of a refused GET = %d, want 500", w.Code)
	}
}

func TestRefusedResponseIsLoggedOnceWithoutItsValue(t *testing.T) {
	doc := apiDocument(`{"/a/{id}":{"parameters":[{"name":"id","in":"path","required":true,"schema":{}}],"get":{"operationId":"getA",` + integerAnswer + `}}}`)
	h, logs := serverOf(t, apiOf(doc).Handle(GET("/a/{id}", func(context.Context, *Request[NoBody]) (*Response[map[string]string], error) {
		return &Response[map[string]string]{Header: http.Header{"X-Secret": {"hunter2"}}, Body: map[string]string{"alice@example.com": "hunter2"}}, nil
	})), nil)
	w := send(h, "GET", "/a/1", false, nil)
	wantProblem(t, w, http.StatusInternalServerError, httpserver.CodeInternal)
	if text := fmt.Sprint(w.Header(), w.Body); strings.Contains(text, "hunter2") {
		t.Errorf("the refused response reached the client: %s", text)
	}
	logs.RequireRecord(t, slog.LevelError, "openapi: response refused", map[string]any{
		"method": "GET", "path": "/a/{id}", "operation_id": "getA", "keyword": "type",
		"location": "/paths/~1a~1{id}/get/responses/200/content/application~1json/schema/additionalProperties",
	})
	wantErrors(t, logs, 1)
	if text := fmt.Sprintf("%+v", logs.Records()); strings.Contains(text, "hunter2") || strings.Contains(text, "alice@example.com") {
		t.Errorf("the log holds the response's data: %s", text)
	}
}

func TestResponseDepthIsBounded(t *testing.T) {
	const tree = `{"type":"array","items":{"$ref":"#/paths/~1a/get/responses/200/content/application~1json/schema"}}`
	doc := apiDocument(`{"/a":{"get":{"responses":{"200":{"description":"ok","content":{"application/json":{"schema":` + tree + `}}}}}}}`)
	var levels int
	h, logs := serverOf(t, apiOf(doc).Handle(Raw("GET", "/a", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, strings.Repeat("[", levels)+strings.Repeat("]", levels))
	}))), nil)

	levels = maxResponseDepth
	if w := send(h, "GET", "/a", false, nil); w.Code != http.StatusOK || w.Body.Len() != 2*levels {
		t.Errorf("%d levels = %d with %d bytes, want them sent", levels, w.Code, w.Body.Len())
	}
	wantErrors(t, logs, 0)

	levels = maxResponseDepth + 1
	w := send(h, "GET", "/a", false, nil)
	wantProblem(t, w, http.StatusInternalServerError, httpserver.CodeInternal)
	logs.RequireRecord(t, slog.LevelError, "openapi: response refused", map[string]any{"keyword": "depth", "location": ""})
	wantErrors(t, logs, 1)
	if text := w.Body.String() + fmt.Sprintf("%+v", logs.Records()); strings.Contains(text, "[[") {
		t.Errorf("the response's data is quoted: %s", text)
	}
}

// wantErrors expects n records at Error level.
func wantErrors(t *testing.T, logs *logtest.Recorder, n int) {
	t.Helper()
	var got int
	for _, record := range logs.Records() {
		if record.Level >= slog.LevelError {
			got++
		}
	}
	if got != n {
		t.Errorf("%d records at Error level, want %d: %+v", got, n, logs.Records())
	}
}

func TestErrorsOfAHandler(t *testing.T) {
	tests := []struct {
		name   string
		err    error
		status int
		code   httpserver.Code
		logged int
	}{
		// 418 and 409 are not declared: what the kit answers is not checked.
		{"rejection", fmt.Errorf("wrapped: %w", &httpserver.Rejection{Status: 418, Code: "teapot", Message: "short"}), 418, "teapot", 0},
		{"request error", &httpserver.RequestError{Status: 409, Code: "conflict", Message: "taken"}, 409, "conflict", 0},
		{"body too large", &http.MaxBytesError{Limit: 1}, 413, httpserver.CodeBodyTooLarge, 0},
		{"any other", errors.New("disk is full"), 500, httpserver.CodeInternal, 1},
		{"nothing at all", nil, 500, httpserver.CodeInternal, 1},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			h, logs := serverOf(t, apiOf(apiDocument(`{"/a":{"get":{`+noContent+`}}}`)).Handle(
				GET("/a", func(context.Context, *Request[NoBody]) (*Response[NoBody], error) { return nil, test.err })), nil)
			w := send(h, "GET", "/a", false, nil)
			wantProblem(t, w, test.status, test.code)
			wantErrors(t, logs, test.logged)
			if strings.Contains(w.Body.String(), "disk") {
				t.Errorf("the cause reached the client: %s", w.Body)
			}
		})
	}
}

func TestHeldResponseIsDiscarded(t *testing.T) {
	start := func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Started", "1")
		_, _ = io.WriteString(w, `{"started":1}`)
	}
	for name, op := range map[string]Operation{
		"error": {method: "GET", path: "/a", endpoint: func(w http.ResponseWriter, _ *http.Request, _ *input, _ *Declaration) error {
			start(w)
			return errors.New("failed late")
		}},
		"panic": Raw("GET", "/a", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			start(w)
			panic("failed late")
		})),
	} {
		t.Run(name, func(t *testing.T) {
			h, _ := serverOf(t, apiOf(apiDocument(`{"/a":{"get":{`+integerAnswer+`}}}`)).Handle(op), nil)
			w := send(h, "GET", "/a", false, nil)
			if w.Code != http.StatusInternalServerError || w.Header().Get("X-Started") != "" || strings.Contains(w.Body.String(), "started") {
				t.Errorf("answer = %d %v %s, want a 500 with nothing of the handler's", w.Code, w.Header(), w.Body)
			}
		})
	}
}
