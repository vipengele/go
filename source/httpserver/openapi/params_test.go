package openapi

import (
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"
)

func TestUnsupportedStyle(t *testing.T) {
	tests := map[string]string{
		"label":              `"in":"path","required":true,"style":"label","schema":{}`,
		"matrix":             `"in":"path","required":true,"style":"matrix","schema":{}`,
		"deepObject":         `"in":"query","style":"deepObject","schema":{"type":"object"}`,
		"spaces":             `"in":"query","style":"spaceDelimited","schema":{"type":"array"}`,
		"pipes":              `"in":"query","style":"pipeDelimited","schema":{"type":"array"}`,
		"object":             `"in":"query","schema":{"type":"object"}`,
		"object among":       `"in":"query","schema":{"anyOf":[{"type":"string"},{"type":"object"}]}`,
		"objects":            `"in":"query","schema":{"type":"array","items":{"type":"object"}}`,
		"object in a tuple":  `"in":"query","schema":{"type":"array","prefixItems":[{"type":"string"},{"type":"object"}]}`,
		"array past a tuple": `"in":"query","schema":{"type":"array","prefixItems":[{}],"items":{"type":"array"}}`,
		"nested array":       `"in":"query","schema":{"type":"array","items":{"type":"array"}}`,
		"content":            `"in":"query","content":{"application/json":{"schema":{}}}`,
	}
	for name, members := range tests {
		t.Run(name, func(t *testing.T) {
			path := "/a"
			if members[6] == 'p' {
				path = "/a/{x}"
			}
			item := `{"parameters":[{"name":"x",` + members + `}],"get":{},"put":{}}`
			_, _, problems := compileStrings(t, apiDocument(`{"`+path+`":`+item+`}`))
			want := []string{"unsupported_style 0 /paths/" + escapePointer(path) + "/parameters/0"}
			if got := places(problems); !slices.Equal(got, want) {
				t.Errorf("problems = %q, want %q", got, want)
			}
		})
	}
}

// parameterChecker is the checker of GET /a/{p} with the parameters, beside p of the given schema.
func parameterChecker(t *testing.T, path, parameters string) *checker {
	t.Helper()
	item := `{"parameters":[{"name":"p","in":"path","required":true,` + path + `}],"get":{"parameters":[` + parameters + `]}}`
	doc := document(`"components":{"schemas":{"Int":{"type":"integer"},"Loop":{"anyOf":[{"$ref":"#/components/schemas/Int"},` +
		`{"type":"array","items":{"$ref":"#/components/schemas/Int"}}]}}},"paths":{"/a/{p}":` + item + `}`)
	checkers, operations, problems := compileStrings(t, doc)
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	return checkers[operations[0]]
}

func TestParameterValues(t *testing.T) {
	c := parameterChecker(t, `"schema":{"type":"array","items":{"type":"string"}}`, `
		{"name":"i","in":"query","schema":{"$ref":"#/components/schemas/Int"}},
		{"name":"n","in":"query","schema":{"type":["number","null"]}},
		{"name":"b","in":"query","schema":{"oneOf":[{"type":"boolean"},{"type":"string"}]}},
		{"name":"s","in":"query","schema":{"type":"string"}},
		{"name":"u","in":"query","schema":{}},
		{"name":"big","in":"query","schema":{"type":["integer","string"]}},
		{"name":"e","in":"query","schema":{"type":"array","items":{"type":"integer"}}},
		{"name":"c","in":"query","explode":false,"schema":{"type":"array","items":{"type":"string"}}},
		{"name":"l","in":"query","schema":{"$ref":"#/components/schemas/Loop"}},
		{"name":"X-List","in":"header","schema":{"type":"array","items":{"type":"integer"}}},
		{"name":"x-one","in":"header","schema":{"type":"string"}},
		{"name":"Accept","in":"header","required":true,"schema":{"type":"integer"}},
		{"name":"authorization","in":"header","required":true,"schema":{"type":"integer"}},
		{"name":"Content-Type","in":"header","required":true,"schema":{"type":"integer"}},
		{"name":"k","in":"cookie","schema":{"type":"integer"}},
		{"name":"ks","in":"cookie","explode":false,"schema":{"type":"array","items":{"type":"string"}}},
		{"name":"ke","in":"cookie","schema":{"type":"array","items":{"type":"string"}}}`)
	r := httptest.NewRequest(http.MethodGet, "/?i=-1.5e1&n=1.5&b=true&s=a+b%2Cc&u=1&big=99999999999999999999"+
		"&e=1&e=2&c=a%2Cb,c&l=3", nil)
	r.Header.Add("X-List", "1, 2")
	r.Header.Add("X-List", "3")
	r.Header.Set("X-One", " a,b")
	r.Header.Set("Cookie", "k=7; ks=a,b; ke=c; ke=d; other=1")

	got, err := c.request(r, map[string]string{"p": "a%2Cb,c%2F"})
	if err != nil {
		t.Fatalf("request() = %v", err)
	}
	want := &input{
		path: map[string]any{"p": []any{"a,b", "c/"}},
		query: map[string]any{
			"i": int64(-15), "n": 1.5, "b": true, "s": "a b,c", "u": "1", "big": "99999999999999999999",
			"e": []any{int64(1), int64(2)}, "c": []any{"a,b", "c"}, "l": []any{int64(3)},
		},
		header: map[string]any{"X-List": []any{int64(1), int64(2), int64(3)}, "x-one": " a,b"},
		cookie: map[string]any{"k": int64(7), "ks": []any{"a", "b"}, "ke": []any{"c", "d"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("request() = %#v, want %#v", got, want)
	}
}

// The operation's parameter replaces the path item's of the same name and place.
func TestOperationParameterOverrides(t *testing.T) {
	c := parameterChecker(t, `"schema":{"type":"string"}`, `{"name":"p","in":"path","required":true,"schema":{"type":"integer"}}`)
	got, err := c.request(httptest.NewRequest(http.MethodGet, "/", nil), map[string]string{"p": "4"})
	if err != nil || got.path["p"] != int64(4) {
		t.Errorf("request() = %v, %v, want p = 4", got, err)
	}
}

func TestParameterErrors(t *testing.T) {
	c := parameterChecker(t, `"schema":{"type":"integer","minimum":2}`, `
		{"name":"r","in":"query","required":true,"schema":{}},
		{"name":"one","in":"query","schema":{}},
		{"name":"i","in":"query","schema":{"type":"integer"}},
		{"name":"a","in":"query","schema":{"type":"array","items":{"type":"integer","maximum":1}}},
		{"name":"H","in":"header","required":true,"schema":{}},
		{"name":"k","in":"cookie","required":true,"schema":{}}`)
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.URL.RawQuery = "one=1&one=2&i=9223372036854775808&a=5&a=6&z=1&y=1&y=2&bad=%zz"
	_, err := c.request(r, map[string]string{"p": "1"})
	wantFields(t, err,
		"path p must be at least 2",
		"query r is required",
		"query one must not be repeated",
		"query i is out of range",
		"query a must be at most 1",
		"header H is required",
		"cookie k is required",
		"query y is not a declared parameter",
		"query z is not a declared parameter",
		"query  is malformed",
	)
}

// A schema that names no type converts by what its enum, const and numeric keywords imply.
func TestParameterImpliedTypes(t *testing.T) {
	c := parameterChecker(t, `"schema":{"type":"string"}`, `
		{"name":"size","in":"query","schema":{"enum":[10,20]}},
		{"name":"ratio","in":"query","schema":{"enum":[1.5]}},
		{"name":"on","in":"query","schema":{"const":true}},
		{"name":"word","in":"query","schema":{"enum":["10","true"]}},
		{"name":"mixed","in":"query","schema":{"enum":[10,"all"]}},
		{"name":"named","in":"query","schema":{"type":"string","minimum":5}},
		{"name":"min","in":"query","schema":{"minimum":5}},
		{"name":"max","in":"query","schema":{"maximum":5}},
		{"name":"above","in":"query","schema":{"exclusiveMinimum":5}},
		{"name":"below","in":"query","schema":{"exclusiveMaximum":5}},
		{"name":"step","in":"query","schema":{"multipleOf":5}},
		{"name":"list","in":"query","schema":{"type":"array","items":{"enum":[1,2]}}},
		{"name":"typed","in":"query","schema":{"type":"array","items":{"allOf":[{"type":"string"}],"minimum":5}}}`)

	r := httptest.NewRequest(http.MethodGet, "/?size=10&ratio=1.5&on=true&word=10&mixed=10&named=1&min=10"+
		"&list=1&list=2&typed=1", nil)
	got, err := c.request(r, map[string]string{"p": "a"})
	if err != nil {
		t.Fatalf("request() = %v", err)
	}
	want := map[string]any{
		"size": int64(10), "ratio": 1.5, "on": true, "word": "10", "mixed": int64(10), "named": "1",
		"min": 10.0, "list": []any{int64(1), int64(2)}, "typed": []any{"1"},
	}
	if !reflect.DeepEqual(got.query, want) {
		t.Errorf("query = %#v, want %#v", got.query, want)
	}

	r = httptest.NewRequest(http.MethodGet, "/?min=1&max=10&above=5&below=5&step=3", nil)
	_, err = c.request(r, map[string]string{"p": "a"})
	wantFields(t, err,
		"query min must be at least 5",
		"query max must be at most 5",
		"query above must be greater than 5",
		"query below must be less than 5",
		"query step must be a multiple of 5",
	)
}

// Each item of an array converts by the schemas of its position: prefixItems, or items past its end.
func TestParameterTupleTypes(t *testing.T) {
	c := parameterChecker(t, `"schema":{"type":"string"}`, `
		{"name":"t","in":"query","schema":{"type":"array","prefixItems":[{"type":"integer"},{"type":"string"}]}},
		{"name":"rest","in":"query","schema":{"type":"array","prefixItems":[{"type":"integer"},{"type":"string"}],
			"items":{"type":"boolean"}}},
		{"name":"implied","in":"query","schema":{"type":"array","prefixItems":[{"enum":[1]},{"enum":["2"]}],
			"items":{"minimum":0}}},
		{"name":"merged","in":"query","schema":{"type":"array","allOf":[{"prefixItems":[{"type":"integer"}]},
			{"prefixItems":[{},{"type":"boolean"}]}],"anyOf":[{"items":{"type":["integer","boolean","string"]}}]}}`)
	r := httptest.NewRequest(http.MethodGet, "/?t=1&t=42&t=3&rest=1&rest=42&rest=true"+
		"&implied=1&implied=2&implied=3&merged=1&merged=true&merged=3", nil)
	got, err := c.request(r, map[string]string{"p": "a"})
	if err != nil {
		t.Fatalf("request() = %v", err)
	}
	want := map[string]any{
		"t":       []any{int64(1), "42", "3"},
		"rest":    []any{int64(1), "42", true},
		"implied": []any{int64(1), "2", 3.0},
		"merged":  []any{int64(1), true, int64(3)},
	}
	if !reflect.DeepEqual(got.query, want) {
		t.Errorf("query = %#v, want %#v", got.query, want)
	}
}

// The text of a parameter is never null, so a null type does not stop the other schemas implying one.
func TestParameterNullBranch(t *testing.T) {
	c := parameterChecker(t, `"schema":{"type":"string"}`, `
		{"name":"size","in":"query","schema":{"anyOf":[{"type":"null"},{"enum":[10,20]}]}},
		{"name":"list","in":"query","schema":{"type":"array","items":{"oneOf":[{"type":"null"},{"const":true}]}}}`)
	r := httptest.NewRequest(http.MethodGet, "/?size=10&list=true", nil)
	got, err := c.request(r, map[string]string{"p": "a"})
	if err != nil {
		t.Fatalf("request() = %v", err)
	}
	want := map[string]any{"size": int64(10), "list": []any{true}}
	if !reflect.DeepEqual(got.query, want) {
		t.Errorf("query = %#v, want %#v", got.query, want)
	}
}

// The schema chooses between the readings of a text, so a branch that only implies a type is reachable
// beside one that names another.
func TestParameterReadings(t *testing.T) {
	const (
		flagOrSize = `{"anyOf":[{"type":"boolean"},{"enum":[10,20]}]}`
		idOrZero   = `{"anyOf":[{"type":"string","format":"uuid"},{"const":0}]}`
		codeOrZero = `{"anyOf":[{"type":"string","pattern":"^[0-9]{3}$"},{"const":0}]}`
		lowOrWord  = `{"anyOf":[{"type":"integer","maximum":5},{"enum":["10","99999999999999999999"]}]}`
		id         = "123e4567-e89b-42d3-a456-426614174000"
		noMatch    = "query x must match an allowed schema"
	)
	list := func(items string) string { return `{"type":"array","items":` + items + `}` }
	tests := []struct {
		name, schema, query string
		want                any
		message             string // of the refusal, "" for a value that is served
	}{
		{"implied integer", flagOrSize, "x=10", int64(10), ""},
		{"named boolean", flagOrSize, "x=true", true, ""},
		{"neither", flagOrSize, "x=30", nil, noMatch},
		{"implied integer beside a string", idOrZero, "x=0", int64(0), ""},
		{"named string", idOrZero, "x=" + id, id, ""},
		{"string that allows the text", `{"anyOf":[{"type":"string"},{"const":0}]}`, "x=5", "5", ""},
		{"string that allows the constant", `{"anyOf":[{"type":"string"},{"const":0}]}`, "x=0", "0", ""},
		{"implied boolean", `{"oneOf":[{"type":"integer"},{"const":true}]}`, "x=true", true, ""},
		{"implied fraction beside an integer", `{"oneOf":[{"type":"integer"},{"const":1.5}]}`, "x=1.5", 1.5, ""},
		{"implied string beside an integer", lowOrWord, "x=10", "10", ""},
		{"implied string past int64", lowOrWord, "x=99999999999999999999", "99999999999999999999", ""},
		{"number and string constants", `{"enum":[10,"20"]}`, "x=20", "20", ""},
		{"integer past int64", `{"type":"integer","minimum":1}`, "x=99999999999999999999", nil, "query x is out of range"},
		{"integer past int64 beside a string", `{"anyOf":[{"type":"integer","minimum":1},{"type":"string","maxLength":2}]}`,
			"x=99999999999999999999", nil, noMatch},
		{"bound without a string", `{"minimum":5}`, "x=1", nil, "query x must be at least 5"},
		{"string with a bound", `{"type":"string","minimum":5,"maxLength":1}`, "x=10", nil, "query x must have at most 1 characters"},
		{"items", list(flagOrSize), "x=true&x=10", []any{true, int64(10)}, ""},
		{"items read apart", list(codeOrZero), "x=123&x=0", []any{"123", int64(0)}, ""},
		{"item that matches nothing", list(flagOrSize), "x=10&x=30", nil, noMatch},
		{"nullable array", `{"anyOf":[` + list(idOrZero) + `,{"type":"null"}]}`, "x=" + id + "&x=0", []any{id, int64(0)}, ""},
		{"tuple", `{"type":"array","prefixItems":[` + flagOrSize + `,{"type":"string"}],"items":` + idOrZero + `}`,
			"x=10&x=10&x=0", []any{int64(10), "10", int64(0)}, ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c := parameterChecker(t, `"schema":{"type":"string"}`, `{"name":"x","in":"query","schema":`+test.schema+`}`)
			got, err := c.request(httptest.NewRequest(http.MethodGet, "/?"+test.query, nil), map[string]string{"p": "a"})
			if test.message != "" {
				wantFields(t, err, test.message)
				return
			}
			if err != nil {
				t.Fatalf("request() = %v", err)
			}
			if !reflect.DeepEqual(got.query["x"], test.want) {
				t.Errorf("x = %#v, want %#v", got.query["x"], test.want)
			}
		})
	}
}

func TestConvert(t *testing.T) {
	integer := conversion{integer: true}
	number := conversion{number: true}
	both := conversion{integer: true, number: true}
	tests := []struct {
		c    conversion
		text string
		want any // nil for an error
	}{
		{integer, "-9223372036854775808", int64(math.MinInt64)},
		{integer, "1.0", int64(1)},
		{integer, "1.5", "1.5"},
		{integer, "01", "01"},
		{integer, "+1", "+1"},
		{integer, " 1", " 1"},
		{integer, "1 ", "1 "},
		{integer, "0x1", "0x1"},
		{integer, "", ""},
		{integer, "1e19", nil},
		{integer, "1e999", nil},
		{integer, "-9223372036854775809", nil},
		{both, "9223372036854775808", 9223372036854775808.0},
		{number, "1e999", "1e999"},
		{number, "NaN", "NaN"},
		{conversion{boolean: true}, "TRUE", "TRUE"},
		{conversion{boolean: true}, "false", false},
	}
	for _, test := range tests {
		got, err := test.c.convert(test.text)
		if got != test.want || (err != nil) != (test.want == nil) {
			t.Errorf("convert(%q) = %#v, %v, want %#v", test.text, got, err, test.want)
		}
	}
}
