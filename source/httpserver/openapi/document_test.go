package openapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"go.vipengele.org/httpserver"
)

// apiDocument is a valid document of the given Paths Object.
func apiDocument(paths string) string {
	return document(`"paths":` + paths)
}

// document is a document of the given members beside the required ones.
func document(members string) string {
	return `{"openapi":"3.1.0","info":{"title":"t","version":"1"},` + members + `}`
}

// schemaDocument is a document whose one component schema is schema.
func schemaDocument(schema string) string {
	return document(`"components":{"schemas":{"S":` + schema + `}}`)
}

func loadStrings(t *testing.T, documents ...string) ([]*operation, []Problem) {
	t.Helper()
	data := make([][]byte, len(documents))
	for i, text := range documents {
		data[i] = []byte(text)
	}
	operations, _, problems := load(t.Context(), data)
	return operations, problems
}

// places renders problems as "kind document pointer".
func places(problems []Problem) []string {
	result := make([]string, len(problems))
	for i, p := range problems {
		result[i] = fmt.Sprintf("%s %d %s", p.Kind, p.Document, p.Pointer)
	}
	return result
}

func TestLoadProblems(t *testing.T) {
	const get = `{"get":{}}`
	param := func(name string) string {
		return `{"parameters":[{"name":"` + name + `","in":"path","required":true,"schema":{}}],"get":{}}`
	}
	tests := []struct {
		name      string
		documents []string
		want      []string
	}{
		{"valid", []string{apiDocument(`{"/a":` + get + `}`)}, nil},
		{"no paths", []string{document(`"components":{}`)}, nil},
		{"yaml", []string{"openapi: 3.1.0"}, []string{"invalid_document 0 "}},
		{"trailing data", []string{apiDocument(`{}`) + "{}"}, []string{"invalid_document 0 "}},
		{"not an object", []string{`[]`}, []string{"invalid_document 0 "}},
		{"no version", []string{`{"info":{"title":"t","version":"1"},"paths":{}}`}, []string{"invalid_document 0 /openapi"}},
		{"version 3.0", []string{strings.Replace(apiDocument(`{}`), "3.1.0", "3.0.3", 1)}, []string{"invalid_document 0 /openapi"}},
		{"version 3.2", []string{strings.Replace(apiDocument(`{}`), "3.1.0", "3.2.0", 1)}, []string{"invalid_document 0 /openapi"}},
		{"wrong type", []string{apiDocument(`7`)}, []string{"invalid_document 0 "}},
		{"unresolved local ref", []string{schemaDocument(`{"$ref":"#/components/schemas/None"}`)}, []string{"invalid_document 0 /components/schemas/S/$ref"}},
		{"every rule broken", []string{`{"openapi":"3.1.0","paths":{"/a/{x}":` + get + `,"b":` + get + `}}`},
			[]string{"invalid_document 0 ", "invalid_document 0 ", "invalid_document 0 "}},
		{"null path item", []string{apiDocument(`{"/a/{x}":{},"/a/{y}":null}`)}, []string{"invalid_document 0 /paths/~1a~1{y}"}},
		{"one path twice in a document", []string{apiDocument(`{"/a/{x}":` + param("x") + `,"/a/{y}":` + param("y") + `}`)},
			[]string{"invalid_document 0 "}},
		{"parameter pattern", []string{apiDocument(`{"/a/{x:.*}":` + param("x") + `}`)}, []string{"invalid_document 0 /paths/~1a~1{x:.*}"}},
		{"undeclared security scheme", []string{apiDocument(`{"/a":{"get":{"security":[{"none":[]}]}}}`)},
			[]string{"invalid_document 0 /paths/~1a/get/security/0/none"}},
		{"undeclared security scheme of the document", []string{document(`"security":[{"none":[]}]`)},
			[]string{"invalid_document 0 /security/0/none"}},
		{"examples and defaults are not checked", []string{schemaDocument(`{"type":"string","default":1,"examples":[2]}`)}, nil},

		{"duplicate operation", []string{apiDocument(`{"/a":` + get + `}`), apiDocument(`{"/a":` + get + `}`)},
			[]string{"duplicate_operation 1 /paths/~1a/get"}},
		{"duplicate operation under another parameter name",
			[]string{apiDocument(`{"/a/{x}":` + param("x") + `}`), apiDocument(`{"/a/{y}":` + param("y") + `}`)},
			[]string{"duplicate_operation 1 /paths/~1a~1{y}/get"}},
		{"one path in two documents", []string{apiDocument(`{"/a":` + get + `}`), apiDocument(`{"/a":{"post":{}}}`)}, nil},

		{"reserved paths", []string{apiDocument(`{"/livez":` + get + `,"/readyz":{},"/livez/":` + get + `}`)},
			[]string{"reserved_path 0 /paths/~1livez", "reserved_path 0 /paths/~1readyz"}},

		{"external refs", []string{schemaDocument(
			`{"properties":{"a":{"$ref":"other.json#/A"},"b":{"$ref":"https://example.com/b"},"c":{"$ref":"#/components/schemas/S"}}}`)},
			[]string{"external_ref 0 /components/schemas/S/properties/a/$ref", "external_ref 0 /components/schemas/S/properties/b/$ref"}},
		{"external ref of a named example",
			[]string{document(`"components":{"examples":{"E":{"$ref":"other.json"}}}`)}, []string{"external_ref 0 /components/examples/E/$ref"}},
		{"external ref of a callback expression called default",
			[]string{apiDocument(`{"/a":{"get":{"callbacks":{"c":{"default":{"$ref":"other.json"}}}}}}`)}, []string{"external_ref 0 "}},

		{"null in an extension a $ref points at",
			[]string{document(`"x-r":{"description":"","content":{"a/b":null}},"paths":{"/a":{"get":{"responses":{"200":{"$ref":"#/x-r"}}}}}`)},
			[]string{"invalid_document 0 /x-r/content/a~1b"}},
		{"ref to a null", []string{document(`"x-r":null,"paths":{"/a":{"get":{"responses":{"200":{"$ref":"#/x-r"}}}}}`)},
			[]string{"invalid_document 0 /paths/~1a/get/responses/200/$ref"}},
		{"ref through a ref", []string{document(`"components":{"pathItems":{"P":{"get":{"responses":{"200":{"description":""}}}}}},
			"paths":{"/a":{"$ref":"#/components/pathItems/P"},"/b":{"get":{"responses":{"200":{"$ref":"#/paths/~1a/get/responses/200"}}}}}`)},
			[]string{"invalid_document 0 /paths/~1b/get/responses/200/$ref"}},
		{"ref past the end of an array", []string{document(`"x-l":[{"type":"string"}],"components":{"schemas":{"S":{"$ref":"#/x-l/1"}}}`)},
			[]string{"invalid_document 0 /components/schemas/S/$ref"}},
		{"refs in a cycle", []string{document(`"components":{"responses":{"A":{"$ref":"#/components/responses/A"}}},
			"paths":{"/a":{"get":{"responses":{"200":{"$ref":"#/components/responses/A"}}}}}`)},
			[]string{"invalid_document 0 ", "invalid_document 0 "}},
		{"null below a misspelt keyword", []string{apiDocument(`{"/a":{"get":{"Responses":{"default":null}}}}`)},
			[]string{"invalid_document 0 "}},
		{"null in a security requirement", []string{apiDocument(`{"/a":{"get":{"security":[null]}}}`)},
			[]string{"invalid_document 0 /paths/~1a/get/security/0"}},
		{"null in literal values", []string{document(`"x-a":null,"components":{
			"schemas":{"S":{"const":null,"default":null,"enum":[null],"example":null,"examples":[null,{"a":null}],"properties":{"b":{"const":{"c":null}}}}},
			"examples":{"E":{"value":{"a":null}}},
			"links":{"L":{"operationId":"o","parameters":{"p":null},"requestBody":null}}},
			"paths":{"/a":{"get":{"operationId":"o"}}}`)}, nil},

		{"several documents", []string{
			"nonsense",
			schemaDocument(`{"$ref":"other.json"}`),
			apiDocument(`{"/readyz":` + get + `,"/a":` + get + `}`),
			document(`"paths":{"/a":` + get + `},"components":{"schemas":{"S":{"$dynamicRef":"#x"}}}`),
		}, []string{
			"invalid_document 0 ",
			"external_ref 1 /components/schemas/S/$ref",
			"reserved_path 2 /paths/~1readyz",
			"dynamic_ref 3 /components/schemas/S/$dynamicRef",
			"duplicate_operation 3 /paths/~1a/get",
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, problems := loadStrings(t, test.documents...)
			if got := places(problems); !slices.Equal(got, test.want) {
				t.Errorf("problems = %q, want %q\n%v", got, test.want, &ProblemsError{Problems: problems})
			}
		})
	}
}

func TestDynamicRef(t *testing.T) {
	const found = `{"$dynamicRef":"#node"}`
	response := func(responses string) string {
		return apiDocument(`{"/a":{"get":{"responses":` + responses + `}}}`)
	}
	tests := []struct {
		name     string
		document string
		want     int
	}{
		{"schema", schemaDocument(found), 1},
		{"array", schemaDocument(`{"allOf":[` + found + `,` + found + `]}`), 2},
		{"property", schemaDocument(`{"properties":{"a":` + found + `}}`), 1},
		{"property called default", schemaDocument(`{"properties":{"default":` + found + `}}`), 1},
		{"property called x-a", schemaDocument(`{"properties":{"x-a":` + found + `}}`), 1},
		{"property called properties", schemaDocument(`{"properties":{"properties":` + found + `}}`), 1},
		{"property called $dynamicRef", schemaDocument(`{"properties":{"$dynamicRef":` + found + `}}`), 1},
		{"definition", schemaDocument(`{"$defs":{"a":` + found + `}}`), 1},
		{"component response called x-a",
			document(`"components":{"responses":{"x-a":{"description":"","content":{"a/b":{"schema":` + found + `}}}}}`), 1},
		{"default response", response(`{"default":{"description":"","content":{"a/b":{"schema":` + found + `}}}}`), 1},

		{"const", schemaDocument(`{"const":` + found + `}`), 0},
		{"enum", schemaDocument(`{"enum":[` + found + `]}`), 0},
		{"default", schemaDocument(`{"default":` + found + `}`), 0},
		{"example", schemaDocument(`{"example":` + found + `}`), 0},
		{"examples", schemaDocument(`{"examples":[` + found + `]}`), 0},
		{"named example", document(`"components":{"examples":{"a":{"value":` + found + `}}}`), 0},
		{"extension", schemaDocument(`{"x-a":` + found + `}`), 0},
		{"extension of the paths", apiDocument(`{"x-a":` + found + `}`), 0},
		{"extension of the responses", response(`{"200":{"description":""},"x-a":` + found + `}`), 0},
		{"property name", schemaDocument(`{"properties":{"$dynamicRef":{}}}`), 0},
		{"pattern property name", schemaDocument(`{"patternProperties":{"$dynamicRef":{}}}`), 0},
		{"definition name", schemaDocument(`{"$defs":{"$dynamicRef":{}}}`), 0},
		{"dependent schema name", schemaDocument(`{"dependentSchemas":{"$dynamicRef":{}}}`), 0},
		{"dependent required name", schemaDocument(`{"dependentRequired":{"$dynamicRef":["a"]}}`), 0},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, problems := loadStrings(t, test.document)
			for _, problem := range problems {
				if problem.Kind != ProblemDynamicRef {
					t.Errorf("unexpected problem: %v", problem)
				}
			}
			if len(problems) != test.want {
				t.Errorf("%d problems, want %d: %v", len(problems), test.want, problems)
			}
		})
	}
}

func TestLoadedOperation(t *testing.T) {
	operations, problems := loadStrings(t, apiDocument(`{}`), document(`
		"paths":{"/a~/{x}":{"$ref":"#/components/pathItems/Shared","post":{"operationId":"own"}}},
		"components":{"pathItems":{"Shared":{
			"parameters":[{"name":"x","in":"path","required":true,"schema":{"maxLength":12345678901234567890}}],
			"get":{"operationId":"shared"}}}}`))
	if len(problems) != 0 {
		t.Fatal(problems)
	}
	want := []struct{ method, id, pointer string }{
		{"GET", "shared", "/components/pathItems/Shared/get"},
		{"POST", "own", "/paths/~1a~0~1{x}/post"},
	}
	if len(operations) != len(want) {
		t.Fatalf("%d operations, want %d", len(operations), len(want))
	}
	for i, op := range operations {
		if op.method != want[i].method || op.spec.OperationID != want[i].id || op.pointer != want[i].pointer {
			t.Errorf("operation = %s %s at %s, want %v", op.method, op.spec.OperationID, op.pointer, want[i])
		}
		if op.document != 1 || op.template.path != "/a~/{x}" || len(op.item.Parameters) != 1 {
			t.Errorf("operation = %+v, want /a~/{x} of document 1 with its parameter", op)
		}
		text, err := json.Marshal(op.raw)
		if err != nil || !strings.Contains(string(text), "12345678901234567890") {
			t.Errorf("raw document = %s, %v; want its numbers as written", text, err)
		}
	}
}

func TestProblemsError(t *testing.T) {
	err := &ProblemsError{Problems: []Problem{
		{Kind: ProblemReservedPath, Document: 2, Pointer: "/paths/~1livez", Message: "one"},
		{Kind: ProblemInvalidDocument, Document: 0, Message: "two"},
		{Kind: ProblemUnknownOperation, Document: -1, Message: "three"},
	}}
	want := "openapi: 3 problem(s)\n" +
		"- document 2 at /paths/~1livez: reserved_path: one\n" +
		"- document 0: invalid_document: two\n" +
		"- unknown_operation: three"
	if got := err.Error(); got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
}

// everything uses each part of a document that later code reads.
const everything = `{
	"openapi":"3.1.0","info":{"title":"t","version":"1"},"x-a":{"b":1},"security":[{"oauth":["a"]}],
	"paths":{
		"/a/{id}":{
			"parameters":[{"name":"id","in":"path","required":true,"schema":{"type":"string","maxLength":9}},{"$ref":"#/components/parameters/Q"}],
			"post":{
				"operationId":"o","security":[{"oauth":["a"]},{"key":[]}],
				"parameters":[
					{"name":"q","in":"query","explode":false,"schema":{"type":"array","maxItems":9,"items":{"type":"integer"}}},
					{"name":"X-H","in":"header","schema":{"allOf":[{"type":"boolean"}]},"example":true},
					{"name":"c","in":"cookie","schema":{"$ref":"#/components/schemas/S"},"examples":{"e":{"value":"v"}}}],
				"requestBody":{"required":true,"content":{
					"application/json":{"schema":{"$ref":"#/components/schemas/O"},"example":{"s":"v"}},
					"multipart/form-data":{"schema":{"type":"object"},"encoding":{"f":{"contentType":"text/plain","headers":{"X-F":{"schema":{}}}}}}}},
				"responses":{
					"200":{"description":"ok",
						"headers":{"X-R":{"schema":{"type":"string"}},"X-S":{"$ref":"#/components/headers/H"}},
						"content":{"application/json":{"schema":{"$ref":"#/components/schemas/O"},
							"examples":{"e":{"$ref":"#/components/examples/E"},"f":{"summary":"s","value":{"s":"v"}}}},"text/plain":{"example":"hi"}},
						"links":{"l":{"operationId":"o","parameters":{"id":"x"},"requestBody":1},"m":{"$ref":"#/components/links/L"}}},
					"4XX":{"$ref":"#/components/responses/R"},
					"default":{"description":"other"}},
				"callbacks":{"cb":{"{$request.body#/url}":{"post":{"responses":{"200":{"description":"ok"}}}}},"cc":{"$ref":"#/components/callbacks/C"}}},
			"put":{"requestBody":{"$ref":"#/components/requestBodies/B"},"responses":{"204":{"description":"none"}}}},
		"/shared":{"$ref":"#/components/pathItems/P"}},
	"webhooks":{"w":{"post":{"responses":{"200":{"description":"ok"}}}}},
	"components":{
		"schemas":{"S":{"type":"string","enum":["v"],"default":"v","minLength":1},
			"O":{"type":["object","null"],"required":["s"],"properties":{"s":{"$ref":"#/components/schemas/S"},"o":{"$ref":"#/components/schemas/O"},"k":{"const":1}},
				"patternProperties":{"^x":{"examples":[1]}},"propertyNames":{"maxLength":9},"additionalProperties":{"oneOf":[{"type":"integer"},{"$ref":"#/components/schemas/S"}]},"$defs":{"d":{"not":{}}}}},
		"parameters":{"Q":{"name":"r","in":"query","style":"form","schema":{"type":"string","maxLength":9}}},
		"requestBodies":{"B":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/S"}}}}},
		"responses":{"R":{"description":"r","content":{"application/problem+json":{"schema":{"type":"object"}}}}},
		"headers":{"H":{"schema":{"type":"integer"}}},
		"examples":{"E":{"value":{"s":"v"}}},
		"links":{"L":{"operationId":"o"}},
		"callbacks":{"C":{"{$url}":{"post":{"responses":{"200":{"description":"ok"}}}}}},
		"pathItems":{"P":{"parameters":[{"$ref":"#/components/parameters/Q"}],"get":{"security":[],"responses":{"4XX":{"$ref":"#/components/responses/R"}}}}},
		"securitySchemes":{"key":{"type":"apiKey","in":"header","name":"K"},
			"oauth":{"type":"oauth2","flows":{"clientCredentials":{"tokenUrl":"https://example.com","scopes":{"a":""}}}}}}}`

// mutate calls visit once for each node below value and each replacement, while the node is replaced.
func mutate(value any, pointer string, replacements []any, visit func(pointer string, replacement any)) {
	each := func(token string, child any, set func(any)) {
		at := pointer + "/" + escapePointer(token)
		for _, replacement := range replacements {
			set(replacement)
			visit(at, replacement)
		}
		set(child)
		mutate(child, at, replacements, visit)
	}
	switch value := value.(type) {
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(value)) {
			each(key, value[key], func(v any) { value[key] = v })
		}
	case []any:
		for n, child := range value {
			each(strconv.Itoa(n), child, func(v any) { value[n] = v })
		}
	}
}

func TestBuildNeverPanicsOnADocument(t *testing.T) {
	build := func(data []byte) error {
		done := make(chan error, 1)
		go func() {
			defer func() {
				if r := recover(); r != nil {
					done <- fmt.Errorf("panic: %v\n%s", r, debug.Stack())
				}
			}()
			var calls int
			_, err := httpserver.New(New(data).CatchAll(counting(&calls))).
				Authenticator(httpserver.Static(authenticator{alice()})).Build(t.Context())
			done <- err
		}()
		select {
		case err := <-done:
			return err
		case <-time.After(20 * time.Second):
			return errors.New("Build does not end")
		}
	}
	if err := build([]byte(everything)); err != nil {
		t.Fatal(err)
	}

	raw, err := decodeJSON([]byte(everything))
	if err != nil {
		t.Fatal(err)
	}
	literal := regexp.MustCompile(`/(example|value|default|const|enum/\d+|examples/\d+|links/\w+/(parameters|requestBody)|x-a)(/|$)`)
	check := func(pointer string, replacement any, data []byte) {
		err := build(data)
		if listed := (*ProblemsError)(nil); err != nil && !errors.As(err, &listed) {
			t.Errorf("%s replaced by %#v: %v", pointer, replacement, err)
		}
		// The library takes a component example whose value is null for one without a value.
		accepted := literal.MatchString(pointer) && !strings.Contains(pointer, "/responses/default") &&
			pointer != "/components/examples/E/value"
		if replacement == nil && accepted != (err == nil) {
			t.Errorf("%s replaced by null: %v", pointer, err)
		}
	}
	var running sync.WaitGroup
	slots := make(chan struct{}, runtime.GOMAXPROCS(0))
	mutate(raw, "", []any{nil, map[string]any{}, []any{}, "x"}, func(pointer string, replacement any) {
		data, err := json.Marshal(raw)
		if err != nil {
			t.Fatal(err)
		}
		slots <- struct{}{}
		running.Go(func() {
			defer func() { <-slots }()
			check(pointer, replacement, data)
		})
	})
	running.Wait()
}
