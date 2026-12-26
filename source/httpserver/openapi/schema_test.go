package openapi

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// compileStrings compiles the operations of documents that load without a problem.
func compileStrings(t *testing.T, documents ...string) (map[*operation]*checker, []*operation, []Problem) {
	t.Helper()
	operations, problems := loadStrings(t, documents...)
	if len(problems) > 0 {
		t.Fatalf("load: %v", problems)
	}
	checkers, problems := compile(operations)
	return checkers, operations, problems
}

// postSchema is a document whose POST /a takes and answers JSON of the schema.
func postSchema(schema string) string {
	content := `{"content":{"application/json":{"schema":` + schema + `}}}`
	return apiDocument(`{"/a":{"post":{"requestBody":` + content + `,"responses":{"200":{"description":"ok",` + content[1:] + `}}}}`)
}

func TestCompileReportsEverySchemaOnce(t *testing.T) {
	const bad = `{"schema":{"type":"string","pattern":"("}}`
	documents := []string{
		document(`"components":{"parameters":{"P":{"name":"q","in":"query",` + bad[1:] + `}},` +
			`"paths":{"/a":{"get":{"parameters":[{"$ref":"#/components/parameters/P"}]},` +
			`"put":{"parameters":[{"$ref":"#/components/parameters/P"}]}},` +
			`"/b":{"post":{"requestBody":{"content":{"application/json":{"schema":{"$schema":"urn:none"}}}}}}}`),
		apiDocument(`{"/c":{"get":{"responses":{"200":{"description":"ok","content":{"text/plain":` + bad + `}}}}}}`),
	}
	_, _, problems := compileStrings(t, documents...)
	want := []string{
		"invalid_schema 0 /components/parameters/P/schema",
		"invalid_schema 0 /paths/~1b/post/requestBody/content/application~1json/schema",
		"invalid_schema 1 /paths/~1c/get/responses/200/content/text~1plain/schema",
	}
	if got := places(problems); !slices.Equal(got, want) {
		t.Errorf("problems = %q, want %q", got, want)
	}
}

// A schema that names a metaschema outside the document does not have it read from a file.
func TestCompileReadsNoFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "meta.json")
	if err := os.WriteFile(file, []byte(`{"$schema":"https://json-schema.org/draft/2020-12/schema"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, problems := compileStrings(t, postSchema(`{"$schema":"file://`+filepath.ToSlash(file)+`"}`))
	want := []string{
		"invalid_schema 0 " + nestedSchema,
		"invalid_schema 0 /paths/~1a/post/responses/200/content/application~1json/schema",
	}
	if got := places(problems); !slices.Equal(got, want) {
		t.Errorf("problems = %q, want %q", got, want)
	}
}

// The schemas a $ref leads to are compiled where the document declares them.
func TestCompileFollowsReferences(t *testing.T) {
	doc := document(`"components":{` +
		`"schemas":{"Name":{"type":"string","maxLength":2},"Any":true},` +
		`"requestBodies":{"B":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/Name"}}}}},` +
		`"responses":{"R":{"description":"ok","content":{"application/json":{"schema":{"$ref":"#/components/schemas/Name"}}}}},` +
		`"pathItems":{"I":{"parameters":[{"name":"q","in":"query","schema":{"$ref":"#/components/schemas/Name"}}],` +
		`"post":{"requestBody":{"$ref":"#/components/requestBodies/B"},"responses":{"200":{"$ref":"#/components/responses/R"}}}}}},` +
		`"paths":{"/a%20b/%25":{"$ref":"#/components/pathItems/I"}}`)
	checkers, operations, problems := compileStrings(t, doc)
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	c := checkers[operations[0]]
	r := httptest.NewRequest(http.MethodPost, "/?q=long", strings.NewReader(`"long"`))
	r.Header.Set("Content-Type", "application/json")
	_, err := c.request(r, nil)
	wantFields(t, err, "query q must have at most 2 characters", "body  must have at most 2 characters")
}

func TestFormats(t *testing.T) {
	asserted := []string{"date-time", "date", "time", "email", "uuid", "uri", "ipv4", "ipv6", "hostname"}
	annotations := []string{
		"duration", "period", "regex", "json-pointer", "relative-json-pointer", "iri", "iri-reference",
		"uri-reference", "uri-template", "semver", "int32", "password",
	}
	for i, format := range slices.Concat(asserted, annotations) {
		t.Run(format, func(t *testing.T) {
			checkers, operations, problems := compileStrings(t, postSchema(`{"type":"string","format":`+strconv.Quote(format)+`}`))
			if len(problems) > 0 {
				t.Fatalf("problems: %v", problems)
			}
			r := httptest.NewRequest(http.MethodPost, "/a", strings.NewReader(`"(%~ {"`))
			r.Header.Set("Content-Type", "application/json")
			_, err := checkers[operations[0]].request(r, nil)
			if i < len(asserted) {
				wantFields(t, err, "body  must be a valid "+format)
			} else if err != nil {
				t.Errorf("request() = %v, want the format to be an annotation", err)
			}
		})
	}
}

// Judging property names in this package leaves the library's judgement of the schemas themselves.
func TestCompileJudgesSchemasByTheirMetaschema(t *testing.T) {
	tests := []struct {
		schema string
		valid  bool
	}{
		{`{"title":5}`, false},
		{`{"readOnly":"yes"}`, false},
		{`{"format":5}`, false},
		{`{"contentEncoding":5}`, false},
		{`{"propertyNames":5}`, false},
		{`{"propertyNames":{"pattern":"("}}`, false},
		{`{"propertyNames":{"title":5}}`, false},
		{`{"propertyNames":false,"title":"t"}`, true},
		{`{"$id":"urn:old","$schema":"http://json-schema.org/draft-07/schema#","items":[true],"propertyNames":{"maxLength":1}}`, true},
	}
	for _, test := range tests {
		doc := func(schema string) string {
			return apiDocument(`{"/a":{"get":{"responses":{"200":{"description":"ok","content":{"application/json":{"schema":` + schema + `}}}}}}}`)
		}
		// The loader has its own judgement of a schema, so only the compiler is given this one.
		operations, _ := loadStrings(t, doc(`{}`))
		raw, err := decodeJSON([]byte(doc(test.schema)))
		if err != nil {
			t.Fatal(err)
		}
		operations[0].raw = raw
		_, problems := compile(operations)
		if valid := len(problems) == 0; valid != test.valid {
			t.Errorf("%s: problems = %v, want valid %t", test.schema, problems, test.valid)
		}
	}
}

// Content is looked up by media type alone, so one of two entries of a media type would be judged by
// the schema of the other.
func TestCompileRefusesContentKeysOfOneMediaType(t *testing.T) {
	const (
		request  = `{"content":{"application/json":{"schema":{"type":"string"}},"application/json; version=2":{}}}`
		response = `{"description":"ok","content":{"application/json":{},"Application/JSON; version=2":{}}}`
	)
	doc := document(`"components":{"responses":{"R":` + response + `}},"paths":{"/a":{` +
		`"post":{"requestBody":` + request + `,"responses":{"200":{"$ref":"#/components/responses/R"}}},` +
		`"put":{"responses":{"200":{"$ref":"#/components/responses/R"}}}}}`)
	_, _, problems := compileStrings(t, doc)
	want := []string{
		"invalid_document 0 /components/responses/R/content/application~1json",
		"invalid_document 0 /paths/~1a/post/requestBody/content/application~1json; version=2",
	}
	got := places(problems)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("problems = %q, want %q", got, want)
	}
	for _, p := range problems {
		keys := []string{`"application/json"`, `"application/json; version=2"`}
		if strings.HasPrefix(p.Pointer, "/components/") {
			keys = []string{`"Application/JSON; version=2"`, `"application/json"`}
		}
		for _, key := range keys {
			if !strings.Contains(p.Message, key) {
				t.Errorf("message of %s = %q, want it to name %s", p.Pointer, p.Message, key)
			}
		}
	}
}

// The loader refuses keys that differ only in case, before compile sees them.
func TestLoadRefusesContentKeysThatDifferInCase(t *testing.T) {
	content := `{"content":{"application/json":{},"Application/JSON":{}}}`
	_, problems := loadStrings(t, apiDocument(`{"/a":{"post":{"requestBody":`+content+`,"responses":{"200":{"description":"ok"}}}}}`))
	if len(problems) == 0 || !strings.Contains(problems[0].Message, `"Application/JSON"`) {
		t.Errorf("problems = %v, want one naming the keys", problems)
	}
}

// What the loader takes from beside a $ref, and what it ignores, decides which schema a request meets. A
// pointer to a schema that is not there names the whole document, which accepts every value.
func TestMembersBesideAReference(t *testing.T) {
	const integer, text, empty = `"schema":{"type":"integer"}`, `"schema":{"type":"string"}`, `"responses":{"204":{"description":""}}`
	components := `"components":{` +
		`"parameters":{"P":{"name":"q","in":"query",` + integer + `}},` +
		`"requestBodies":{"B":{"content":{"application/json":{` + integer + `}}}},` +
		`"responses":{"R":{"description":"","content":{"application/json":{` + integer + `}}}},` +
		`"pathItems":{"I":{"parameters":[{"name":"q","in":"query",` + integer + `}],"get":{` + empty + `}}}},"paths":`
	for _, test := range []struct{ name, item, location string }{
		{"parameter", `{"get":{"parameters":[{"$ref":"#/components/parameters/P",` + text + `}],` + empty + `}}`, "/components/parameters/P/schema"},
		{"request body", `{"post":{"requestBody":{"$ref":"#/components/requestBodies/B","content":{}},` + empty + `}}`,
			"/components/requestBodies/B/content/application~1json/schema"},
		{"response", `{"get":{"responses":{"200":{"$ref":"#/components/responses/R","content":{}}}}}`,
			"/components/responses/R/content/application~1json/schema"},
		{"path item with an empty list", `{"$ref":"#/components/pathItems/I","parameters":[]}`, "/components/pathItems/I/parameters/0/schema"},
		{"path item with a list", `{"$ref":"#/components/pathItems/I","parameters":[{"name":"q","in":"query",` + text + `}]}`,
			"/paths/~1a/parameters/0/schema"},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := checkerOf(t, document(components+`{"/a":`+test.item+`}`))
			var schema *jsonschema.Schema
			switch {
			case len(c.params) > 0:
				schema = c.params[0].schema
			case c.body != nil:
				schema = c.body.content["application/json"]
			default:
				schema = c.answer["200"]["application/json"]
			}
			if _, location, _ := strings.Cut(schema.Location, "#"); location != test.location {
				t.Errorf("schema = %q, want %q", location, test.location)
			}
		})
	}
}

func TestCompileRefusesUnknownResponseKeys(t *testing.T) {
	for key, valid := range map[string]bool{
		"100": true, "200": true, "599": true, "1XX": true, "5XX": true, "default": true, "x-note": true,
		"2xx": false, "20X": false, "2X0": false, "0XX": false, "6XX": false, "099": false, "600": false,
		"99": false, "2000": false, "Default": false, "foo": false,
	} {
		responses := `{"204":{"description":""},"` + key + `":{"description":""}}`
		shared := document(`"components":{"pathItems":{"I":{"get":{"responses":` + responses + `}}}},` +
			`"paths":{"/a":{"$ref":"#/components/pathItems/I"},"/b":{"$ref":"#/components/pathItems/I"}}`)
		_, _, problems := compileStrings(t, shared)
		var want []string
		if !valid {
			want = []string{"invalid_document 0 /components/pathItems/I/get/responses/" + key}
		}
		if got := places(problems); !slices.Equal(got, want) {
			t.Errorf("%s: problems = %q, want %q", key, got, want)
		}
	}
}
