package openapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"go.vipengele.org/httpserver"
)

const (
	etagRef      = `"headers":{"etag":{"$ref":"#/components/headers/Tag"}},`
	anyJSON      = `"content":{"application/json":{}}`
	ifNoneHeader = `{"name":"if-none-match","in":"header","schema":{"type":"string"}}`
)

// mockDocument declares operations with and without what an ETag and a 304 need.
func mockDocument() string {
	tagged := `"200":{"description":"ok",` + etagRef + anyJSON + `}`
	notModified := `"304":{"description":"same"}`
	get := func(id string, parameters, responses string) string {
		return `{"get":{"operationId":"` + id + `","parameters":[` + parameters + `],"responses":{` + responses + `}}}`
	}
	return document(`"components":{"headers":{"Tag":{"schema":{"type":"string"}}}},"paths":{
		"/items/{number}":{"get":{"operationId":"getItem","parameters":[
			{"name":"number","in":"path","required":true,"schema":{"type":"integer"}},
			{"name":"status","in":"query","schema":{"type":"array","items":{"type":"string"}}},
			{"name":"page","in":"query","schema":{"type":"integer"}},` + ifNoneHeader + `],
			"responses":{` + tagged + `,` + notModified + `}}},
		"/items":{"post":{"operationId":"createItem","requestBody":{"content":{"application/json":{"schema":{"properties":{
			"parent":{"properties":{"repository":{},"number":{}}},"tags":{}}}}}},
			"responses":{` + tagged + `,"201":{"description":"made",` + anyJSON + `}}}},
		"/list":` + get("list", `{"name":"If-None-Match","in":"header","schema":{"type":"array","items":{"type":"string"}}}`,
		`"2XX":{"description":"ok",`+etagRef+anyJSON+`},"3XX":{"description":"same"}`) + `,
		"/no304":` + get("no304", ifNoneHeader, tagged) + `,
		"/undeclared":` + get("undeclared", "", tagged+`,`+notModified) + `,
		"/untagged":` + get("untagged", ifNoneHeader, `"200":{"description":"ok",`+anyJSON+`},`+notModified) + `,
		"/head":{"head":{"operationId":"head","responses":{` + tagged + `}}}}`)
}

const mockYAML = `
- operation: getItem
  response: {body: {name: general}}
- operation: getItem
  request: {path: {number: 1}}
  response: {body: {name: one}, headers: {Cache-Control: no-cache}}
- operation: getItem
  request: {path: {number: 1}, query: {status: [ready, held]}}
  response: {body: {name: one-filtered}}
- operation: getItem
  request: {path: {number: 1}, query: {page: 2}}
  response: {body: {name: one-paged}}
- operation: getItem
  request: {path: {number: 2}, query: {page: 1}}
  response: {body: {name: first}}
- operation: getItem
  request: {query: {status: [a], page: 1}}
  response: {body: {name: second}}
- operation: createItem
  request: {body: {parent: {repository: shop}}}
  response: {status: 201, body: {name: child}}
- operation: createItem
  request: {body: {parent: {repository: shop, number: 1}, tags: [a, b]}}
  response: {status: 201, body: null}
- operation: createItem
  response: {body: {name: created}}
- operation: list
  response: {body: {name: list}}
- operation: no304
  response: {body: {}}
- operation: undeclared
  response: {body: {}}
- operation: untagged
  response: {body: {}}
- operation: head
  response: {body: {}}
`

func loadMock(t *testing.T, yaml string, documents ...string) *Cases {
	t.Helper()
	data := make([][]byte, len(documents))
	for i, text := range documents {
		data[i] = []byte(text)
	}
	cases, err := LoadCases(t.Context(), fstest.MapFS{"cases.yaml": {Data: []byte(yaml)}}, data...)
	if err != nil {
		t.Fatalf("LoadCases: %v", err)
	}
	return cases
}

func mockServer(t *testing.T, cases *Cases, documents ...string) http.Handler {
	t.Helper()
	h, _ := serverOf(t, apiOf(documents...).CatchAll(cases.Answer), nil)
	return h
}

func wantAnswer(t *testing.T, w *httptest.ResponseRecorder, status int, body string) {
	t.Helper()
	if w.Code != status || w.Body.String() != body {
		t.Errorf("answer = %d %s, want %d %s", w.Code, w.Body, status, body)
	}
}

func TestTheFittingCaseNamingTheMostValuesAnswers(t *testing.T) {
	h := mockServer(t, loadMock(t, mockYAML, mockDocument()), mockDocument())
	for target, name := range map[string]string{
		"/items/9":                                 "general",
		"/items/1":                                 "one",
		"/items/1?status=held&status=ready":        "one-filtered",
		"/items/1?status=held&status=held":         "one",
		"/items/1?page=2&status=ready":             "one-paged",
		"/items/2?page=1&status=a":                 "first", // as specific as "second", and read first
		"/items/3?page=1&status=a":                 "second",
		"/items/1?page=2&status=ready&status=held": "one-filtered",
	} {
		t.Run(target, func(t *testing.T) {
			wantAnswer(t, send(h, "GET", target, false, nil), 200, `{"name":"`+name+`"}`)
		})
	}
}

// A client chooses how long its lists and texts are, so hashing them for each case multiplies the two.
// Every hash of an item allocates, so the allocations of an answer count them.
func TestARequestIsHashedOnceHoweverManyCasesThereAre(t *testing.T) {
	long := strings.Repeat("x", 100)
	items := make([]any, 500)
	for i := range items {
		items[i] = long + strconv.Itoa(i)
	}
	allocations := func(method, path string, req Request[any], named string, count int) float64 {
		var yaml strings.Builder
		for i := range count {
			// Each case has a list as long as that of the request, so only hashing tells them apart.
			others := slices.Repeat([]string{"y" + strconv.Itoa(i)}, len(items))
			fmt.Fprintf(&yaml, named, strings.Join(others, ","))
		}
		cases := loadMock(t, yaml.String(), mockDocument())
		req.Operation = &Declaration{Method: method, Path: path}
		return testing.AllocsPerRun(5, func() {
			if _, err := cases.Answer(t.Context(), &req); err == nil {
				t.Fatal("a case fits")
			}
		})
	}
	for name, test := range map[string]struct {
		method, path, named string
		req                 Request[any]
	}{
		"query": {"GET", "/items/{number}", "- {operation: getItem, request: {query: {status: [%s]}}, response: {body: {}}}\n",
			Request[any]{Query: map[string]any{"status": items}}},
		"body": {"POST", "/items", "- {operation: createItem, request: {body: {tags: [%s]}}, response: {body: {}}}\n",
			Request[any]{Body: map[string]any{"tags": items}}},
	} {
		t.Run(name, func(t *testing.T) {
			few := allocations(test.method, test.path, test.req, test.named, 1)
			many := allocations(test.method, test.path, test.req, test.named, 20)
			if many > few+float64(len(items)) {
				t.Errorf("an answer allocates %.0f times with 1 case and %.0f with 20", few, many)
			}
		})
	}
}

func TestBodyMembersDecideTheCase(t *testing.T) {
	h := mockServer(t, loadMock(t, mockYAML, mockDocument()), mockDocument())
	for body, want := range map[string]struct {
		status int
		body   string
	}{
		`{"parent":{"repository":"shop","number":7},"other":1}`:          {201, `{"name":"child"}`},
		`{"parent":{"repository":"shop","number":1.0},"tags":["a","b"]}`: {201, `null`},
		`{"parent":{"repository":"shop","number":1},"tags":["b","a"]}`:   {201, `{"name":"child"}`},
		`{"parent":{"repository":"other"}}`:                              {200, `{"name":"created"}`},
		`{"parent":"shop"}`:                                              {200, `{"name":"created"}`},
		`[1]`:                                                            {200, `{"name":"created"}`},
	} {
		t.Run(body, func(t *testing.T) {
			w := send(h, "POST", "/items", false, strings.NewReader(body), "Content-Type", "application/json")
			wantAnswer(t, w, want.status, want.body)
		})
	}
}

// A body of a type whose schema is not the one that judges the cases is not checked, so its numbers can
// be of any length. One longer than maxNumberLength fits no case, whatever its value.
func TestANumberLongerThanACaseNamesFitsNone(t *testing.T) {
	doc := apiDocument(`{"/a":{"post":{"operationId":"a","requestBody":{"content":{
		"application/json":{"schema":{"properties":{"n":{"type":"integer"}}}},
		"application/merge-patch+json":{},"*/*":{}}},` + noContent + `}}}`)
	h := mockServer(t, loadMock(t, `[{operation: a, request: {body: {n: 1}}, response: {status: 204}}]`, doc), doc)
	longest := "1." + strings.Repeat("0", maxNumberLength-len("1."))
	for _, mediaType := range []string{"application/merge-patch+json", "application/x+json"} {
		t.Run(mediaType, func(t *testing.T) {
			post := func(number string) *httptest.ResponseRecorder {
				return send(h, "POST", "/a", false, strings.NewReader(`{"n":`+number+`}`), "Content-Type", mediaType)
			}
			wantAnswer(t, post("1.0"), 204, "")
			wantAnswer(t, post(longest), 204, "")
			wantProblem(t, post(longest+"0"), http.StatusNotImplemented, "no_mock_case")
		})
	}
}

func TestATextBodyIsSentAsWritten(t *testing.T) {
	doc := apiDocument(`{"/text":{"get":{"operationId":"text",
		"responses":{"200":{"description":"ok","content":{"text/plain":{}}}}}}}`)
	h := mockServer(t, loadMock(t, `[{operation: text, response: {body: "a <b>\n\"c\""}}]`, doc), doc)
	wantAnswer(t, send(h, "GET", "/text", false, nil), 200, "a <b>\n\"c\"")
}

func TestARequestThatNoCaseFitsIs501(t *testing.T) {
	given := apiDocument(`{"/a/{id}":{"get":{"parameters":[{"name":"id","in":"path","required":true,"schema":{"type":"string"}}],
		` + noContent + `}},"/b":{"get":{"operationId":"getB",` + noContent + `}}}`)
	other := apiDocument(`{"/other":{"get":{"operationId":"getOther",` + noContent + `}}}`)
	h := mockServer(t, loadMock(t, `[]`, given), given, other)
	for target, name := range map[string]string{"/a/1": "GET /a/{id}", "/b": "getB", "/other": "getOther"} {
		w := send(h, "GET", target, false, nil)
		wantProblem(t, w, http.StatusNotImplemented, "no_mock_case")
		if !strings.Contains(w.Body.String(), "no mock case of "+name+" fits") {
			t.Errorf("%s: %s does not name %s", target, w.Body, name)
		}
	}
}

func TestAnETagIsGivenWhereTheDocumentDeclaresIt(t *testing.T) {
	h := mockServer(t, loadMock(t, mockYAML, mockDocument()), mockDocument())
	get := send(h, "GET", "/items/1", false, nil)
	tag := get.Header().Get("ETag")
	if len(tag) < 3 || tag[0] != '"' || tag[len(tag)-1] != '"' {
		t.Fatalf("ETag = %q, want a strong tag", tag)
	}
	if head := send(h, "HEAD", "/items/1", false, nil); head.Header().Get("ETag") != tag {
		t.Errorf("HEAD ETag = %q, want %q", head.Header().Get("ETag"), tag)
	}
	if other := send(h, "GET", "/items/9", false, nil).Header().Get("ETag"); other == tag || other == "" {
		t.Errorf("ETag of another body = %q", other)
	}
	for method, target := range map[string]string{"GET": "/untagged", "HEAD": "/head", "POST": "/items"} {
		w := send(h, method, target, false, strings.NewReader(""))
		if w.Code != 200 || w.Header().Get("ETag") != "" {
			t.Errorf("%s %s = %d with ETag %q, want 200 without", method, target, w.Code, w.Header().Get("ETag"))
		}
	}
}

func TestIfNoneMatchIsAnswered304WhereTheDocumentAllowsIt(t *testing.T) {
	h := mockServer(t, loadMock(t, mockYAML, mockDocument()), mockDocument())
	for _, target := range []string{"/items/1", "/list"} {
		tag := send(h, "GET", target, false, nil).Header().Get("ETag")
		for field, status := range map[string]int{
			tag: 304, "W/" + tag: 304, "*": 304, `"x", ` + tag: 304, `"a,b" , W/"c",` + tag + `,`: 304,
			`"x"`: 200, strings.Trim(tag, `"`): 200, tag + `, x`: 200, `"x" ` + tag: 200, `"` + tag: 200,
			`"a b", ` + tag: 200,
		} {
			w := send(h, "GET", target, false, nil, "If-None-Match", field)
			if w.Code != status || w.Header().Get("ETag") != tag || (w.Body.Len() == 0) != (status == 304) {
				t.Errorf("%s with %q = %d %s %s, want %d", target, field, w.Code, w.Header(), w.Body, status)
			}
		}
	}
	tag := send(h, "GET", "/items/1", false, nil).Header().Get("ETag")
	w := send(h, "HEAD", "/items/1", false, nil, "If-None-Match", tag)
	if w.Code != 304 || w.Header().Get("Cache-Control") != "no-cache" || w.Header().Get("Content-Type") != "" {
		t.Errorf("answer = %d %s, want a 304 with Cache-Control and no Content-Type", w.Code, w.Header())
	}
	for _, target := range []string{"/no304", "/undeclared"} {
		if w := send(h, "GET", target, false, nil, "If-None-Match", "*"); w.Code != 200 || w.Header().Get("ETag") == "" {
			t.Errorf("%s = %d %s, want the full answer with its ETag", target, w.Code, w.Header())
		}
	}
}

func TestAFunctionAnswersInPlaceOfCases(t *testing.T) {
	cases := loadMock(t, mockYAML, mockDocument())
	shared := &Response[any]{Body: map[string]any{"name": "function"}}
	own := &Response[any]{Header: http.Header{"etag": {`"mine, own"`}}, Body: []byte(`{}`)}
	own.Header.Set("Content-Type", "application/json")
	for id, handler := range map[string]Handler[any, any]{
		"getItem": func(context.Context, *Request[any]) (*Response[any], error) { return shared, nil },
		"no304":   func(context.Context, *Request[any]) (*Response[any], error) { return own, nil },
		"list": func(context.Context, *Request[any]) (*Response[any], error) {
			return nil, &httpserver.Rejection{Status: 409, Code: "busy", Message: "busy"}
		},
		"untagged": func(context.Context, *Request[any]) (*Response[any], error) { return nil, nil },
		"undeclared": func(context.Context, *Request[any]) (*Response[any], error) {
			return &Response[any]{Body: func() {}}, nil
		},
	} {
		if err := cases.Func(id, handler); err != nil {
			t.Fatal(err)
		}
	}
	h := mockServer(t, cases, mockDocument())

	w := send(h, "GET", "/items/1", false, nil)
	wantAnswer(t, w, 200, `{"name":"function"}`)
	tag := w.Header().Get("ETag")
	if tag == "" || w.Header().Get("Content-Type") != "application/json" {
		t.Errorf("headers = %s, want an ETag and JSON", w.Header())
	}
	wantAnswer(t, send(h, "GET", "/items/1", false, nil, "If-None-Match", tag), 304, "")
	if shared.Status != 0 || shared.Header != nil {
		t.Errorf("the response of the function is changed: %+v", shared)
	}
	if got := send(h, "GET", "/no304", false, nil).Header().Get("ETag"); got != `"mine, own"` {
		t.Errorf("ETag = %q, want that of the function", got)
	}
	wantProblem(t, send(h, "GET", "/list", false, nil), 409, "busy")
	wantProblem(t, send(h, "GET", "/untagged", false, nil), 500, httpserver.CodeInternal)
	wantProblem(t, send(h, "GET", "/undeclared", false, nil), 500, httpserver.CodeInternal)
}

// counted is encoded as the number of times it has been.
type counted struct{ times int }

func (c *counted) MarshalJSON() ([]byte, error) {
	c.times++
	return []byte(strconv.Itoa(c.times)), nil
}

func TestAnETagIsOfTheBytesSent(t *testing.T) {
	cases := loadMock(t, `[]`, mockDocument())
	if err := cases.Func("getItem", func(context.Context, *Request[any]) (*Response[any], error) {
		return &Response[any]{Body: &counted{}}, nil
	}); err != nil {
		t.Fatal(err)
	}
	w := send(mockServer(t, cases, mockDocument()), "GET", "/items/1", false, nil)
	if want := fmt.Sprintf(`"%x"`, sha256.Sum256(w.Body.Bytes())); w.Code != 200 || w.Header().Get("ETag") != want {
		t.Errorf("answer = %d %s with ETag %s, want 200 with %s", w.Code, w.Body, w.Header().Get("ETag"), want)
	}
}

// A 304 would tell a client that the refused body is the one it holds, and leave the refusal unlogged.
func TestA304StandsOnlyForA200TheServerSends(t *testing.T) {
	doc := apiDocument(`{"/a":{"get":{"operationId":"a","parameters":[` + ifNoneHeader + `],"responses":{
		"200":{"description":"ok","headers":{"ETag":{"schema":{"type":"string"}}},"content":{"application/json":{
			"schema":{"properties":{"name":{}},"additionalProperties":false}}}},
		"304":{"description":"same"}}}}}`)
	cases := loadMock(t, `[]`, doc)
	var body map[string]any
	if err := cases.Func("a", func(context.Context, *Request[any]) (*Response[any], error) {
		return &Response[any]{Body: body}, nil
	}); err != nil {
		t.Fatal(err)
	}
	h := mockServer(t, cases, doc)

	body = map[string]any{"name": "n", "secret": "s"}
	for _, headers := range [][]string{nil, {"If-None-Match", "*"}} {
		w := send(h, "GET", "/a", false, nil, headers...)
		wantProblem(t, w, 500, httpserver.CodeInternal)
		if tag := w.Header().Get("ETag"); tag != "" {
			t.Errorf("with %q: ETag = %q, want none", headers, tag)
		}
	}
	body = map[string]any{"name": "n"}
	wantAnswer(t, send(h, "GET", "/a", false, nil, "If-None-Match", "*"), 304, "")
}

func TestFuncRefuses(t *testing.T) {
	one := apiDocument(`{"/a":{"get":{"operationId":"a",` + noContent + `}},"/b":{"get":{"operationId":"b",` + noContent + `}}}`)
	two := apiDocument(`{"/c":{"get":{"operationId":"b",` + noContent + `}}}`)
	cases := loadMock(t, `[]`, one, two)
	handler := counting(new(int))
	if err := cases.Func("a", handler); err != nil {
		t.Fatal(err)
	}
	for name, test := range map[string]struct {
		id      string
		handler Handler[any, any]
		want    string
	}{
		"unknown": {"z", handler, "no document declares"},
		"shared":  {"b", handler, "both declare"},
		"nil":     {"a", nil, "is nil"},
		"second":  {"a", handler, "already"},
	} {
		if err := cases.Func(test.id, test.handler); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: Func = %v, want %q", name, err, test.want)
		}
	}
}

func TestAFunctionErrorIsReturnedUnchanged(t *testing.T) {
	cases := loadMock(t, `[]`, mockDocument())
	failed := errors.New("failed")
	if err := cases.Func("getItem", func(context.Context, *Request[any]) (*Response[any], error) { return nil, failed }); err != nil {
		t.Fatal(err)
	}
	req := &Request[any]{Operation: &Declaration{ID: "getItem", Method: "GET", Path: "/items/{number}"}}
	if _, err := cases.Answer(t.Context(), req); err != failed {
		t.Errorf("error = %v, want %v", err, failed)
	}
}

func TestWithoutGeneralListsTheOperationsWithoutAnAnswer(t *testing.T) {
	doc := apiDocument(`{"/d":{"get":{` + noContent + `}},"/b":{"post":{"operationId":"postB",` + noContent + `},
		"get":{"operationId":"getB",` + noContent + `}},"/a":{"get":{"operationId":"getA",` + noContent + `}},
		"/c/{id}":{"get":{"operationId":"getC","parameters":[{"name":"id","in":"path","required":true,"schema":{"type":"string"}}],
		` + noContent + `}}}`)
	cases := loadMock(t, `
- {operation: getA, response: {status: 204}}
- {operation: getC, request: {path: {id: x}}, response: {status: 204}}
`, doc)
	if err := cases.Func("getB", counting(new(int))); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, declared := range cases.WithoutGeneral() {
		got = append(got, declared.Method+" "+declared.Path)
	}
	if want := []string{"POST /b", "GET /c/{id}", "GET /d"}; !slices.Equal(got, want) {
		t.Errorf("WithoutGeneral = %q, want %q", got, want)
	}
}

func TestAnswerGivesACopyOfTheCase(t *testing.T) {
	cases := loadMock(t, mockYAML, mockDocument())
	h, _ := serverOf(t, apiOf(mockDocument()).CatchAll(func(ctx context.Context, req *Request[any]) (*Response[any], error) {
		res, err := cases.Answer(ctx, req)
		if err == nil {
			if data, ok := res.Body.([]byte); ok {
				res.Header.Add("X-Seen", "yes")
				defer copy(data, bytes.Repeat([]byte(" "), len(data)))
				res.Body = slices.Clone(data)
			}
		}
		return res, err
	}), nil)
	var wait sync.WaitGroup
	for range 20 {
		wait.Go(func() {
			w := send(h, "GET", "/items/1", false, nil)
			wantAnswer(t, w, 200, `{"name":"one"}`)
			if seen := w.Header().Values("X-Seen"); len(seen) != 1 {
				t.Errorf("X-Seen = %q, want once", seen)
			}
		})
	}
	wait.Wait()
}
