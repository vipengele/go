package openapi

import (
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.vipengele.org/httpserver"
)

// unboundedIn returns the unbounded schemas of a document as "pointer: the keyword that would bound it".
func unboundedIn(t *testing.T, doc string) []string {
	t.Helper()
	operations, problems := loadStrings(t, doc)
	if len(problems) > 0 {
		t.Fatalf("load: %v", problems)
	}
	var found []string
	for _, p := range unbounded(operations) {
		if p.Kind != ProblemUnboundedSchema || p.Document != 0 {
			t.Errorf("problem = %v", p)
		}
		found = append(found, p.Pointer+": "+regexp.MustCompile("propertyNames|maxLength|maxItems").FindString(p.Message))
	}
	return found
}

// documentOfBody is a document whose POST /a takes a body of the media type.
func documentOfBody(mediaType, schema, schemas string) string {
	return document(`"components":{"schemas":{` + schemas + `}},"paths":{"/a":{"post":{"requestBody":{"content":{"` + mediaType +
		`":{"schema":` + schema + `}}}}}}`)
}

func TestUnboundedSchemas(t *testing.T) {
	const s = `{"type":"string"}`
	tests := []struct {
		name, schema string
		want         []string // without the pointer of the schema
	}{
		{"a string", s, []string{": maxLength"}},
		{"an array", `{"type":"array"}`, []string{": maxItems"}},
		{"both among several types", `{"type":["string","array","null"]}`, []string{": maxLength", ": maxItems"}},
		{"the bound of the other type", `{"type":"string","maxItems":1}`, []string{": maxLength"}},
		{"a pattern, a format and a minLength", `{"type":"string","pattern":"^a$","format":"uuid","minLength":1}`, []string{": maxLength"}},
		{"first items with others allowed", `{"type":"array","prefixItems":[true]}`, []string{": maxItems"}},
		{"bounded", `{"type":["string","array"],"maxLength":0,"maxItems":0}`, nil},
		{"an enum", `{"type":["string","array"],"enum":["a"]}`, nil},
		{"a const, null too", `{"type":["string","null"],"const":null}`, nil},
		{"first items with no others", `{"type":"array","prefixItems":[true],"items":false}`, nil},
		{"other types", `{"type":["object","integer","null"]}`, nil},
		{"no type nor a keyword that costs with the size", `{"minLength":1,"minItems":1,"format":"uuid"}`, nil},
		{"a pattern without a type", `{"pattern":"a"}`, []string{": maxLength"}},
		{"a pattern beside another type", `{"type":"integer","pattern":"a"}`, []string{": maxLength"}},
		{"a pattern beside a const", `{"pattern":"a","const":"a"}`, nil},
		{"items without a type", `{"items":{}}`, []string{": maxItems"}},
		{"first items without a type", `{"prefixItems":[true]}`, []string{": maxItems"}},
		{"contains without a type", `{"contains":true}`, []string{": maxItems"}},
		{"uniqueItems without a type", `{"uniqueItems":true}`, []string{": maxItems"}},
		{"unevaluatedItems without a type", `{"unevaluatedItems":false}`, []string{": maxItems"}},
		{"items beside a type that is no array", `{"type":"integer","items":{}}`, nil},
		{"names matched by a pattern", `{"type":"object","patternProperties":{"a":true}}`, []string{": propertyNames"}},
		{"names without a maxLength", `{"patternProperties":{"a":true},"propertyNames":{"minLength":1}}`, []string{": propertyNames"}},
		{"names of any length", `{"patternProperties":{"a":true},"propertyNames":true}`, []string{": propertyNames"}},
		{"names with a maxLength", `{"patternProperties":{"a":true},"propertyNames":{"maxLength":5}}`, nil},
		{"names of an enum", `{"patternProperties":{"a":true},"propertyNames":{"enum":["a"]}}`, nil},
		{"names of a const", `{"patternProperties":{"a":true},"propertyNames":{"const":"a"}}`, nil},
		{"no pattern for names", `{"patternProperties":{}}`, nil},
		{"names in an object of an enum", `{"patternProperties":{"a":true},"enum":[{"a":1}]}`, nil},
		{"a boolean", `true`, nil},
		{"lists", `{"maxItems":5,"allOf":[true,` + s + `],"anyOf":[` + s + `],"oneOf":[` + s + `],"prefixItems":[` + s + `]}`,
			[]string{"/allOf/1: maxLength", "/anyOf/0: maxLength", "/oneOf/0: maxLength", "/prefixItems/0: maxLength"}},
		{"conditions", `{"if":` + s + `,"then":` + s + `,"else":` + s + `}`, []string{"/if: maxLength", "/then: maxLength", "/else: maxLength"}},
		{"elements", `{"maxItems":5,"items":` + s + `,"contains":` + s + `,"unevaluatedItems":` + s + `}`,
			[]string{"/items: maxLength", "/contains: maxLength", "/unevaluatedItems: maxLength"}},
		{"members", `{"additionalProperties":` + s + `,"propertyNames":` + s + `,"unevaluatedProperties":` + s + `}`,
			[]string{"/additionalProperties: maxLength", "/propertyNames: maxLength", "/unevaluatedProperties: maxLength"}},
		{"by name", `{"propertyNames":{"maxLength":5},"properties":{"a/b":` + s + `},"patternProperties":{"a/b":` + s + `},"dependentSchemas":{"a/b":` + s + `}}`,
			[]string{"/properties/a~1b: maxLength", "/patternProperties/a~1b: maxLength", "/dependentSchemas/a~1b: maxLength"}},
		{"what judges no value by itself", `{"not":{"type":"string","items":{}},"$defs":{"S":` + s + `},"default":` + s + `,"examples":[` + s + `]}`, nil},
		{"a bound in another branch", `{"maxLength":5,"allOf":[` + s + `,{"maxLength":5}]}`, []string{"/allOf/0: maxLength"}},
		{"beside a schema that does not compile", `{"properties":{"a":{"type":"string","pattern":"("}}}`, []string{"/properties/a: maxLength"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var want []string
			for _, at := range test.want {
				want = append(want, nestedSchema+at)
			}
			if got := unboundedIn(t, documentOfBody("application/json", test.schema, "")); !slices.Equal(got, want) {
				t.Errorf("unbounded = %q, want %q", got, want)
			}
		})
	}
}

// A schema is reported once, where it is written, and only where it judges what a caller sends.
func TestWhereSchemasNeedBounds(t *testing.T) {
	const s = `{"type":"string"}`
	const ref = `{"$ref":"#/components/schemas/S"}`
	const at = "/paths/~1a/post/requestBody/content/"
	const component = "/components/schemas/S: maxLength"
	parameter := func(name, in string) string {
		return `{"name":"` + name + `","in":"` + in + `","required":true,"schema":` + s + `}`
	}
	tests := []struct {
		name, doc string
		want      []string
	}{
		{"two references to one schema", documentOfBody("application/json", `{"$ref":"#/components/schemas/S","maxLength":5,"allOf":[`+ref+`]}`, `"S":`+s),
			[]string{component}},
		{"a recursive schema", documentOfBody("application/json", ref, `"S":{"type":"string","additionalProperties":`+ref+`}`), []string{component}},
		{"a JSON type", documentOfBody("application/problem+json; charset=utf-8", s, ""),
			[]string{at + "application~1problem+json; charset=utf-8/schema: maxLength"}},
		{"a type that no schema judges", documentOfBody("text/plain", s, ""), nil},
		{"a range that states a rule", documentOfBody("image/*", ref, `"S":{"type":"string","pattern":"a"}`), []string{component}},
		{"a range that takes bytes", documentOfBody("image/*", `{"type":"string","format":"binary"}`, ""), nil},
		{"parameters, but for a header the server ignores", apiDocument(`{"/{id}":{"parameters":[` + parameter("id", "path") + `,` + parameter("q", "query") +
			`],"get":{"parameters":[` + parameter("H", "header") + `,` + parameter("Accept", "header") + `,` + parameter("c", "cookie") + `]}}}`),
			[]string{"/paths/~1{id}/parameters/0/schema: maxLength", "/paths/~1{id}/parameters/1/schema: maxLength",
				"/paths/~1{id}/get/parameters/0/schema: maxLength", "/paths/~1{id}/get/parameters/2/schema: maxLength"}},
		{"a response and a component no request uses", document(`"components":{"schemas":{"S":` + s + `}},"paths":{"/a":{"get":{"responses":{"200":{
			"description":"ok","content":{"application/json":{"schema":` + s + `}}}}}}}`), nil},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := unboundedIn(t, test.doc); !slices.Equal(got, test.want) {
				t.Errorf("unbounded = %q, want %q", got, test.want)
			}
		})
	}
}

func TestBuildRefusesUnboundedSchemasUnlessTheyAreAllowed(t *testing.T) {
	doc := []byte(postSchema(`{"type":"string"}`))
	calls := 0
	_, err := httpserver.New(New(doc).CatchAll(counting(&calls))).Build(t.Context())
	var problems *ProblemsError
	if !errors.As(err, &problems) || !slices.Equal(places(problems.Problems), []string{"unbounded_schema 0 " + nestedSchema}) {
		t.Errorf("Build = %v, want one unbounded_schema", err)
	}
	h, _ := serverOf(t, New(doc).AllowUnboundedSchemas().CatchAll(counting(&calls)), nil)
	send(h, "POST", "/a", false, strings.NewReader(`"any"`), "Content-Type", "application/json")
	if calls != 1 {
		t.Errorf("the handler ran %d times, want once", calls)
	}
}
