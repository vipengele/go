package openapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

const casesDocument = `{
  "openapi": "3.1.0", "info": {"title": "t", "version": "1"},
  "components": {"securitySchemes": {"key": {"type": "apiKey", "in": "query", "name": "api_key"}}},
  "paths": {
    "/issues/{number}": {
      "parameters": [{"name": "number", "in": "path", "required": true, "schema": {"type": "integer", "minimum": 1}}],
      "get": {
        "operationId": "getIssue",
        "security": [{"key": []}],
        "parameters": [
          {"name": "status", "in": "query", "schema": {"type": "array", "items": {"enum": ["ready", "held"]}}},
          {"name": "labels", "in": "query", "explode": false, "schema": {"type": "array", "items": {"type": "string"}}},
          {"name": "limit", "in": "query", "schema": {"type": "number"}},
          {"name": "X-Trace", "in": "header", "schema": {"type": "string"}}
        ],
        "responses": {
          "200": {"description": "d", "content": {"application/json": {"schema": {
            "type": "object", "required": ["number"], "additionalProperties": false,
            "properties": {"number": {"type": "integer"}, "title": {"type": "string"}}}}, "text/plain": {}}},
          "201": {"description": "d", "content": {"text/csv": {}}},
          "202": {"description": "d", "content": {"text/*": {}}},
          "203": {"description": "d", "content": {"text/csv": {}, "text/plain": {}}},
          "204": {"description": "d"},
          "3XX": {"description": "d", "content": {"application/json": {}}}
        }
      }
    },
    "/notes": {"post": {"operationId": "addNote",
      "parameters": [{"name": "limit", "in": "query", "schema": {"type": "number"}}],
      "requestBody": {"content": {"application/json": {"schema": {"type": "object", "properties": {"a": {}}}}}},
      "responses": {"204": {"description": "d"}}}},
    "/other": {"get": {"operationId": "other", "responses": {"default": {"description": "d"}}}},
    "/head": {"head": {"operationId": "head", "responses": {"200": {"description": "d", "content": {"application/json": {}}}}}}
  }
}`

const sharedDocument = `{
  "openapi": "3.1.0", "info": {"title": "t", "version": "1"},
  "paths": {"/shared": {"get": {"operationId": "other", "responses": {"200": {"description": "d"}}}}}
}`

// caseErrors loads the files and returns their problems.
func caseErrors(t *testing.T, files map[string]string, documents ...string) []Problem {
	t.Helper()
	var data [][]byte
	for _, document := range documents {
		data = append(data, []byte(document))
	}
	cases, err := LoadCases(t.Context(), caseFiles(files), data...)
	if err == nil {
		return nil
	}
	var problems *ProblemsError
	if !errors.As(err, &problems) || cases != nil {
		t.Fatalf("got %v and %v, want no cases and a *ProblemsError", cases, err)
	}
	return problems.Problems
}

func TestLoadCasesChecksEachCase(t *testing.T) {
	const get = "- operation: getIssue\n  "
	ok := func(response string) string { return get + "response: " + response + "\n" }
	request := func(request string) string {
		return get + "request: " + request + "\n  response: {body: {number: 1}}\n"
	}
	twice := func(first, second string) string { return request(first) + request(second) }
	note := func(request string) string {
		return "- operation: addNote\n  request: " + request + "\n  response: {status: 204}\n"
	}
	notes := func(first, second string) string { return note(first) + note(second) }
	tests := []struct {
		name, file string
		kind       ProblemKind // empty when the file passes
		want       []string    // parts of the one message
	}{
		{name: "unknown operation", file: "- {operation: nothing, response: {}}\n",
			kind: ProblemUnknownOperation, want: []string{"a.yaml:1:", `"nothing"`}},
		{name: "shared operationId", file: "- {operation: other, response: {}}\n",
			kind: ProblemSharedOperationID, want: []string{"documents 0 and 1", `"other"`}},
		{name: "undeclared path parameter", file: request("{path: {id: 1}}"),
			kind: ProblemInvalidCaseParameter, want: []string{"path parameter id is not declared"}},
		{name: "a header is not a query parameter", file: request("{query: {X-Trace: a}}"),
			kind: ProblemInvalidCaseParameter, want: []string{"not declared"}},
		{name: "a credential", file: request("{query: {api_key: a}}"),
			kind: ProblemInvalidCaseParameter, want: []string{"not declared"}},
		{name: "refused path value", file: request("{path: {number: 0}}"),
			kind: ProblemInvalidCaseParameter, want: []string{"a.yaml:2:", "number must be at least 1"}},
		{name: "refused item", file: request("{query: {status: [ready, gone]}}"),
			kind: ProblemInvalidCaseParameter, want: []string{"status must be one of"}},
		{name: "a comma is within its item", file: request(`{query: {status: "ready,held"}}`),
			kind: ProblemInvalidCaseParameter, want: []string{"status must be one of"}},
		{name: "list for one value", file: request("{query: {limit: [1, 2]}}"),
			kind: ProblemInvalidCaseParameter, want: []string{"limit takes one value"}},
		{name: "empty list", file: request("{query: {labels: []}}"),
			kind: ProblemInvalidCaseParameter, want: []string{"empty list"}},
		{name: "same path as read", file: twice("{path: {number: 7}}", `{path: {number: "7"}}`),
			kind: ProblemDuplicateCase, want: []string{"a.yaml:4:", "the case at a.yaml:1"}},
		{name: "same query in another order", file: twice("{query: {status: [ready, held]}}", "{query: {status: [held, ready]}}"),
			kind: ProblemDuplicateCase},
		{name: "one value is a list of one", file: twice("{query: {labels: a}}", "{query: {labels: [a]}}"),
			kind: ProblemDuplicateCase},
		{name: "equal numbers", file: notes("{query: {limit: 1}, body: {a: 1}}", "{query: {limit: 1.0}, body: {a: 1.0}}"),
			kind: ProblemDuplicateCase},
		{name: "two general cases", file: ok("{body: {number: 1}}") + ok("{body: {number: 2}}"), kind: ProblemDuplicateCase},
		{name: "a list counts its entries", file: twice("{query: {labels: [a, a]}}", "{query: {labels: [a]}}")},
		{name: "another value", file: notes("{body: {a: 1}}", `{body: {a: "1"}}`)},
		// A null body is one the case names, which is not an object, and not one it leaves out.
		{name: "a null body is a body", file: notes("{}", "{body: null}"),
			kind: ProblemInvalidCaseBody, want: []string{"a.yaml:5:", "request.body is not an object"}},

		{name: "no status", file: ok("{status: 100}"),
			kind: ProblemInvalidCaseResponse, want: []string{"100 is not the status"}},
		{name: "status of four digits", file: ok("{status: 1000}"),
			kind: ProblemInvalidCaseResponse, want: []string{"1000 is not the status"}},
		{name: "the highest status", file: ok("{status: 999}"),
			kind: ProblemInvalidCaseResponse, want: []string{"declares no 999 response"}},
		{name: "undeclared status", file: ok("{status: 205}"),
			kind: ProblemInvalidCaseResponse, want: []string{"declares no 205 response"}},
		{name: "undeclared error status as a problem",
			file: ok("{status: 404, headers: {Content-Type: application/problem+json}, body: {title: t}}")},
		{name: "undeclared error status as JSON", file: ok("{status: 404, body: {title: t}}"),
			kind: ProblemInvalidCaseResponse, want: []string{"declares no 404 response"}},
		{name: "undeclared content type", file: ok("{headers: {Content-Type: text/html}, body: a}"),
			kind: ProblemInvalidCaseResponse, want: []string{`does not declare the Content-Type "text/html"`}},
		{name: "JSON among several", file: ok("{body: {number: 1}}")},
		{name: "the one type", file: ok(`{status: 201, body: "a,b"}`)},
		{name: "a range needs the type named", file: ok("{status: 202, body: a}"),
			kind: ProblemInvalidCaseResponse, want: []string{"name a Content-Type", "text/*"}},
		{name: "a type under a range", file: ok("{status: 202, headers: {Content-Type: text/html}, body: a}")},
		{name: "several types", file: ok("{status: 203, body: a}"),
			kind: ProblemInvalidCaseResponse, want: []string{"text/csv, text/plain"}},
		{name: "not text", file: ok("{status: 201, body: {a: 1}}"),
			kind: ProblemInvalidCaseResponse, want: []string{"text/csv has to be text"}},
		{name: "a body where none is declared", file: ok("{status: 204, body: a}"),
			kind: ProblemInvalidCaseResponse, want: []string{"204 response takes no body"}},
		{name: "no body where none is declared", file: ok("{status: 204}")},
		{name: "a range of statuses", file: ok("{status: 302, body: null}")},
		{name: "no body of JSON", file: ok("{}"),
			kind: ProblemInvalidCaseResponse, want: []string{"200 response needs a body"}},
		{name: "no body of HEAD", file: "- {operation: head, response: {}}\n"},
		{name: "every place of the body", file: ok("{body: {title: 2, extra: true}}"),
			kind: ProblemInvalidCaseResponse, want: []string{
				`is missing the property "number"`, "/title must be string", "/extra is not allowed"}},
		{name: "a number out of range", file: ok("{body: {number: 1e99999}}"),
			kind: ProblemInvalidCaseResponse, want: []string{"/number is out of range"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// The shared operationId is a problem only of a case that names it.
			problems := caseErrors(t, map[string]string{"a.yaml": test.file}, casesDocument, sharedDocument)
			if test.kind == "" {
				if len(problems) > 0 {
					t.Fatalf("got %v, want no problem", problems)
				}
				return
			}
			if len(problems) != 1 || problems[0].Kind != test.kind || problems[0].Document != -1 {
				t.Fatalf("got %v, want one %s", problems, test.kind)
			}
			for _, part := range test.want {
				if !strings.Contains(problems[0].Message, part) {
					t.Errorf("got %q, want it to hold %q", problems[0].Message, part)
				}
			}
		})
	}
}

func TestAPathParameterIsNeverEmpty(t *testing.T) {
	doc := apiDocument(`{
		"/a/{id}": {"get": {"operationId": "whole", "parameters": [
			{"name": "id", "in": "path", "required": true, "schema": {"type": "string"}},
			{"name": "q", "in": "query", "schema": {"type": "string"}}], ` + noContent + `}},
		"/b/{id}.txt": {"get": {"operationId": "part", "parameters": [
			{"name": "id", "in": "path", "required": true, "schema": {"type": "string"}}], ` + noContent + `}},
		"/c/{id}": {"get": {"operationId": "list", "parameters": [
			{"name": "id", "in": "path", "required": true, "schema": {"type": "array", "items": {"type": "string"}}}], ` + noContent + `}}}`)
	for _, wrong := range []string{`whole, request: {path: {id: ""}}`, `part, request: {path: {id: ""}}`, `list, request: {path: {id: [""]}}`} {
		problems := caseErrors(t, map[string]string{"a.yaml": "- {operation: " + wrong + ", response: {status: 204}}\n"}, doc)
		if len(problems) != 1 || problems[0].Kind != ProblemInvalidCaseParameter || !strings.Contains(problems[0].Message, "id is empty") {
			t.Errorf("%s: got %v, want one problem of an empty id", wrong, problems)
		}
	}
	h := mockServer(t, loadMock(t, `[{operation: whole, request: {query: {q: ""}}, response: {status: 204}},
		{operation: list, request: {path: {id: ["", ""]}}, response: {status: 204}}]`, doc), doc)
	for _, target := range []string{"/a/x?q=", "/c/,"} {
		wantAnswer(t, send(h, "GET", target, false, nil), 204, "")
	}
}

func TestARequestValueEqualsOneOfTheSameKindAlone(t *testing.T) {
	kinds := map[string]any{
		"null": nil, "boolean": true, "text": "1", "number": json.Number("1"),
		"list": []any{json.Number("1")}, "object": map[string]any{"a": json.Number("1")},
	}
	for name, want := range kinds {
		for other, got := range kinds {
			if equal := newComparer().equal(got, expect(&judge{}, want)); equal != (name == other) {
				t.Errorf("a request's %s equals a case's %s: %t", other, name, equal)
			}
		}
	}
	for name, pair := range map[string][2]any{
		"boolean": {true, false}, "text": {"a", "b"}, "number": {json.Number("1"), json.Number("2")},
		"list":             {[]any{"a"}, []any{"b"}},
		"list by length":   {[]any{"a"}, []any{"a", "a"}},
		"object":           {map[string]any{"a": "a"}, map[string]any{"a": "b"}},
		"object by length": {map[string]any{"a": "a"}, map[string]any{"a": "a", "b": "b"}},
	} {
		if newComparer().equal(pair[0], expect(&judge{}, pair[1])) {
			t.Errorf("%s: two different values are equal", name)
		}
	}
	for _, number := range []any{int64(1), float64(1), json.Number("1.0")} {
		if !newComparer().equal(number, expect(&judge{}, int64(1))) {
			t.Errorf("%T: 1 is not equal to 1", number)
		}
	}
}

// Expanding the exponents of such numbers takes memory and time without bound.
func TestHugeNumbersAreComparedAsWritten(t *testing.T) {
	huge := json.Number("1e999999999")
	equal := func(a, b any) bool { return newComparer().equal(a, expect(&judge{}, b)) }
	if !equal(huge, huge) || equal(huge, json.Number("1e999999998")) {
		t.Error("got a wrong comparison of huge numbers")
	}
}

func TestLoadCasesListsTheProblemsOfEveryFile(t *testing.T) {
	problems := caseErrors(t, map[string]string{
		"a.yaml": "- {operation: nothing, response: {}}\n",
		"b.yaml": "- {operation: getIssue}\n",
		"c.yaml": "- {operation: getIssue, request: {path: {number: x}}, response: {status: 205}}\n",
	}, casesDocument)
	want := []string{"b.yaml:1:", "a.yaml:1:", "c.yaml:1:", "c.yaml:1:"}
	if len(problems) != len(want) {
		t.Fatalf("got %v, want %d problems", problems, len(want))
	}
	for i, problem := range problems {
		if !strings.HasPrefix(problem.Message, want[i]) {
			t.Errorf("problem %d is %q, want it to begin %q", i, problem.Message, want[i])
		}
	}
}

func TestLoadCasesReturnsTheProblemsOfADocumentAlone(t *testing.T) {
	problems := caseErrors(t, map[string]string{"a.yaml": "not a list"}, `{"openapi": "3.0.0"}`)
	for _, problem := range problems {
		if problem.Kind != ProblemInvalidDocument {
			t.Errorf("got %v, want only problems of the document", problem)
		}
	}
	if len(problems) == 0 {
		t.Error("got no problem")
	}
}

func TestACaseIsKeptAsItIsServed(t *testing.T) {
	cases, err := LoadCases(t.Context(), caseFiles(map[string]string{"a.yaml": `- operation: getIssue
  request: {path: {number: 7}, query: {labels: a, limit: 2}}
  response: {headers: {Cache-Control: no-cache}, body: {title: <a&b>, number: 1.0}}
`}), []byte(casesDocument))
	if err != nil {
		t.Fatal(err)
	}
	var got []*readyCase
	for _, op := range cases.operations {
		got = append(got, cases.cases[op]...)
	}
	want := []*readyCase{{
		file: "a.yaml", line: 1,
		path: map[string]expected{"number": expect(&judge{}, int64(7))},
		query: map[string]expected{
			"labels": {value: []any{"a"}, digest: (&judge{}).unordered([]any{"a"})},
			"limit":  expect(&judge{}, float64(2)),
		},
		response: &Response[any]{
			Status: http.StatusOK,
			Header: http.Header{"Cache-Control": {"no-cache"}, "Content-Type": {"application/json"}},
			Body:   []byte(`{"number":1.0,"title":"<a&b>"}`),
		},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}
