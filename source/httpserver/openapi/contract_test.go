package openapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"go.vipengele.org/commons/securityctx"
	"go.vipengele.org/httpserver"
	"go.vipengele.org/httpserver/openapi"
)

// The types below are the format of the case files, which testdata/contract/README.md describes.
type caseFile struct {
	Documents map[string]json.RawMessage `json:"documents"`
	Cases     []contractCase             `json:"cases"`
}

type contractCase struct {
	Name      string          `json:"name"`
	Documents []string        `json:"documents"`
	Server    serverSetup     `json:"server"`
	Handlers  []handlerSetup  `json:"handlers"`
	CatchAll  *behaviour      `json:"catchAll"`
	Request   *contractReq    `json:"request"`
	Expect    *expectation    `json:"expect"`
	Startup   *startupOutcome `json:"startup"`
}

type serverSetup struct {
	// Authenticator holds the accepted bearer tokens. Nil is no authenticator.
	Authenticator []string `json:"authenticator"`
	// Authorizer holds what is decided about each token: "allow", "refuse" or "fail". Nil is no authorizer.
	Authorizer     map[string]string `json:"authorizer"`
	AllowedHosts   []string          `json:"allowedHosts"`
	AllowedOrigins []string          `json:"allowedOrigins"`
	CORS           *struct {
		Methods []string `json:"methods"`
		Headers []string `json:"headers"`
	} `json:"cors"`
	MaxBodyBytes int64 `json:"maxBodyBytes"`
}

type behaviour struct {
	Respond *struct {
		Status      int    `json:"status"`
		ContentType string `json:"contentType"`
		Body        string `json:"body"`
	} `json:"respond"`
	Refuse *struct {
		Status int             `json:"status"`
		Code   httpserver.Code `json:"code"`
	} `json:"refuse"`
}

type handlerSetup struct {
	Operation string `json:"operation"`
	behaviour
}

type contractReq struct {
	Method  string            `json:"method"`
	Target  string            `json:"target"`
	Headers map[string]string `json:"headers"`
	Body    *string           `json:"body"`
}

type expectation struct {
	Status           int          `json:"status"`
	Code             string       `json:"code"`
	Allow            []string     `json:"allow"`
	Errors           []errorPlace `json:"errors"`
	Operation        string       `json:"operation"`
	CatchAll         bool         `json:"catchAll"`
	Body             *string      `json:"body"`
	PreflightGranted bool         `json:"preflightGranted"`
	Asked            *question    `json:"asked"`
}

// question is what the authorizer is asked.
type question struct {
	Caller    string                `json:"caller"`
	Operation string                `json:"operation"`
	Security  []map[string][]string `json:"security"`
}

type errorPlace struct {
	In   string `json:"in"`
	Path string `json:"path"`
}

type startupOutcome struct {
	Problems []openapi.ProblemKind `json:"problems"`
}

func TestContract(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("testdata", "contract", "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no case files: %v", err)
	}
	for _, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		var file caseFile
		if err := decoder.Decode(&file); err != nil || len(file.Cases) == 0 {
			t.Fatalf("%s: %d cases, %v", path, len(file.Cases), err)
		}
		for _, c := range file.Cases {
			t.Run(strings.TrimSuffix(filepath.Base(path), ".json")+"/"+c.Name, func(t *testing.T) {
				runCase(t, file.Documents, c)
			})
		}
	}
}

// called is the operation whose handler ran.
type called struct {
	operation string
	catchAll  bool
}

func runCase(t *testing.T, documents map[string]json.RawMessage, c contractCase) {
	t.Helper()
	if (c.Startup == nil) != (c.Request != nil && c.Expect != nil) {
		t.Fatal("a case has either request and expect, or startup")
	}
	var calls []called
	api := apiOfCase(t, documents, c, &calls)
	var asked []question
	if c.Server.Authorizer != nil {
		api.Authorizer(decisions{c.Server.Authorizer, &asked})
	}
	server, err := builderOf(api, c.Server).Build(t.Context())
	if c.Startup != nil {
		wantProblems(t, err, c.Startup.Problems)
		return
	}
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	var body io.Reader
	if c.Request.Body != nil {
		body = strings.NewReader(*c.Request.Body)
	}
	r := httptest.NewRequest(c.Request.Method, c.Request.Target, body)
	r.Host = "localhost"
	for name, value := range c.Request.Headers {
		if http.CanonicalHeaderKey(name) == "Host" {
			r.Host = value
			continue
		}
		r.Header.Set(name, value)
	}
	w := httptest.NewRecorder()
	server.Handler.ServeHTTP(w, r)
	wantAnswer(t, c.Request, c.Expect, w, calls)
	var wantAsked []question
	if c.Expect.Asked != nil {
		wantAsked = []question{*c.Expect.Asked}
	}
	if !reflect.DeepEqual(asked, wantAsked) {
		t.Errorf("the authorizer was asked %v, want %v", asked, wantAsked)
	}
}

func apiOfCase(t *testing.T, documents map[string]json.RawMessage, c contractCase, calls *[]called) *openapi.API {
	t.Helper()
	var data [][]byte
	for _, name := range c.Documents {
		document, ok := documents[name]
		if !ok {
			t.Fatalf("no document %q", name)
		}
		data = append(data, document)
	}
	api := openapi.New(data...)
	for _, h := range c.Handlers {
		method, path, _ := strings.Cut(h.Operation, " ")
		api.Handle(openapi.Typed(method, path, handlerOf(t, h.behaviour, false, calls)))
	}
	if c.CatchAll != nil {
		api.CatchAll(handlerOf(t, *c.CatchAll, true, calls))
	}
	return api
}

func handlerOf(t *testing.T, b behaviour, catchAll bool, calls *[]called) openapi.Handler[any, any] {
	t.Helper()
	if (b.Respond == nil) == (b.Refuse == nil) {
		t.Fatal("a handler has either respond or refuse")
	}
	return func(_ context.Context, req *openapi.Request[any]) (*openapi.Response[any], error) {
		*calls = append(*calls, called{req.Operation.Method + " " + req.Operation.Path, catchAll})
		if b.Refuse != nil {
			return nil, &httpserver.Rejection{Status: b.Refuse.Status, Code: b.Refuse.Code, Message: "refused"}
		}
		res := &openapi.Response[any]{Status: b.Respond.Status, Header: http.Header{}}
		if b.Respond.ContentType != "" {
			res.Header.Set("Content-Type", b.Respond.ContentType)
		}
		if b.Respond.Body != "" {
			res.Body = []byte(b.Respond.Body)
		}
		return res, nil
	}
}

func builderOf(api *openapi.API, setup serverSetup) *httpserver.Builder {
	b := httpserver.New(api).Addr("127.0.0.1:0").AllowedHosts(setup.AllowedHosts...).AllowedOrigins(setup.AllowedOrigins...)
	if setup.Authenticator != nil {
		b.Authenticator(httpserver.Static(tokens(setup.Authenticator)))
	}
	if setup.CORS != nil {
		b.CORS(httpserver.CORSOptions{Methods: setup.CORS.Methods, Headers: setup.CORS.Headers})
	}
	if setup.MaxBodyBytes != 0 {
		b.MaxBodyBytes(setup.MaxBodyBytes)
	}
	return b
}

// tokens authenticates "Authorization: Bearer <token>" for each token it holds, as the user of that name.
type tokens []string

func (tokens) Challenge() string { return "Bearer" }

func (a tokens) Authenticate(r *http.Request) (securityctx.Principal, error) {
	token, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !bearer || !slices.Contains(a, token) {
		return nil, errors.New("no accepted credentials")
	}
	return securityctx.User(token), nil
}

// decisions is an Authorizer that records what it is asked.
type decisions struct {
	of    map[string]string
	asked *[]question
}

func (d decisions) Authorize(_ context.Context, caller securityctx.Principal, op *openapi.Declaration) (bool, error) {
	*d.asked = append(*d.asked, question{caller.ID(), op.Method + " " + op.Path, op.Security})
	if d.of[caller.ID()] == "fail" {
		return true, errors.New("the store is down")
	}
	return d.of[caller.ID()] == "allow", nil
}

func wantProblems(t *testing.T, err error, want []openapi.ProblemKind) {
	t.Helper()
	var problems *openapi.ProblemsError
	if !errors.As(err, &problems) {
		t.Fatalf("Build = %v, want the problems %q", err, want)
	}
	var got []openapi.ProblemKind
	for _, p := range problems.Problems {
		got = append(got, p.Kind)
	}
	slices.Sort(got)
	want = slices.Sorted(slices.Values(want))
	if !slices.Equal(slices.Compact(got), want) {
		t.Errorf("problems = %q, want %q: %v", slices.Compact(got), want, err)
	}
}

func wantAnswer(t *testing.T, r *contractReq, want *expectation, w *httptest.ResponseRecorder, calls []called) {
	t.Helper()
	answer := w.Body.String()
	if (want.PreflightGranted || want.Body != nil) && (want.Code != "" || want.Errors != nil) {
		t.Fatal("code and errors are not checked beside body or preflightGranted")
	}

	var wantCalls []called
	if want.Operation != "" {
		wantCalls = []called{{want.Operation, want.CatchAll}}
	}
	if !slices.Equal(calls, wantCalls) {
		t.Errorf("handlers run = %v, want %v", calls, wantCalls)
	}

	if want.PreflightGranted {
		if w.Code < 200 || w.Code > 299 || w.Header().Get("Access-Control-Allow-Origin") != r.Headers["Origin"] {
			t.Errorf("answer = %d %v, want a granted preflight", w.Code, w.Header())
		}
		return
	}
	if w.Code != want.Status {
		t.Fatalf("status = %d %s, want %d", w.Code, answer, want.Status)
	}
	if want.Allow != nil {
		allow := strings.Split(w.Header().Get("Allow"), ", ")
		slices.Sort(allow)
		if !slices.Equal(allow, slices.Sorted(slices.Values(want.Allow))) {
			t.Errorf("Allow = %q, want %q", allow, want.Allow)
		}
	}
	if want.Body != nil {
		if answer != *want.Body {
			t.Errorf("body = %q, want %q", answer, *want.Body)
		}
		return
	}
	// A response to HEAD has no body on the wire, so there is no problem to read.
	if want.Status < 400 || r.Method == http.MethodHead {
		if want.Code != "" || want.Errors != nil {
			t.Fatal("code and errors are those of a refusal with a body")
		}
		return
	}
	wantRefusal(t, want, w)
}

// wantRefusal expects the problem details every refusal has.
func wantRefusal(t *testing.T, want *expectation, w *httptest.ResponseRecorder) {
	t.Helper()
	if got := w.Header().Get("Content-Type"); got != "application/problem+json" {
		t.Errorf("Content-Type = %q", got)
	}
	var problem struct {
		Type      string       `json:"type"`
		Title     string       `json:"title"`
		Status    int          `json:"status"`
		Detail    string       `json:"detail"`
		Instance  string       `json:"instance"`
		Code      string       `json:"code"`
		RequestID string       `json:"request_id"`
		Errors    []errorPlace `json:"errors"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &problem); err != nil {
		t.Fatalf("body %q: %v", w.Body, err)
	}
	for member, value := range map[string]string{
		"type": problem.Type, "title": problem.Title, "detail": problem.Detail,
		"instance": problem.Instance, "request_id": problem.RequestID,
	} {
		if value == "" {
			t.Errorf("the problem has no %s: %s", member, w.Body)
		}
	}
	if problem.Status != want.Status || want.Code == "" || problem.Code != want.Code {
		t.Errorf("problem = %d %q, want %d %q", problem.Status, problem.Code, want.Status, want.Code)
	}
	if want.Status != http.StatusBadRequest && problem.Errors != nil {
		t.Errorf("errors on a %d: %s", want.Status, w.Body)
	}
	if want.Errors != nil {
		if got, wanted := places(problem.Errors), places(want.Errors); !slices.Equal(got, wanted) {
			t.Errorf("errors = %q, want %q", got, wanted)
		}
	}
}

// places lists where the errors are, each once.
func places(errs []errorPlace) []string {
	var result []string
	for _, e := range errs {
		result = append(result, e.In+" "+e.Path)
	}
	slices.Sort(result)
	return slices.Compact(result)
}
