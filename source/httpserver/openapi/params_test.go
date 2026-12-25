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
		"label":        `"in":"path","required":true,"style":"label","schema":{}`,
		"matrix":       `"in":"path","required":true,"style":"matrix","schema":{}`,
		"deepObject":   `"in":"query","style":"deepObject","schema":{"type":"object"}`,
		"spaces":       `"in":"query","style":"spaceDelimited","schema":{"type":"array"}`,
		"pipes":        `"in":"query","style":"pipeDelimited","schema":{"type":"array"}`,
		"object":       `"in":"query","schema":{"type":"object"}`,
		"object among": `"in":"query","schema":{"anyOf":[{"type":"string"},{"type":"object"}]}`,
		"objects":      `"in":"query","schema":{"type":"array","items":{"type":"object"}}`,
		"nested array": `"in":"query","schema":{"type":"array","items":{"type":"array"}}`,
		"content":      `"in":"query","content":{"application/json":{"schema":{}}}`,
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

func TestConvert(t *testing.T) {
	integer := parameter{integer: true}
	number := parameter{number: true}
	both := parameter{integer: true, number: true}
	tests := []struct {
		p    parameter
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
		{parameter{boolean: true}, "TRUE", "TRUE"},
		{parameter{boolean: true}, "false", false},
	}
	for _, test := range tests {
		got, err := test.p.convert(test.text)
		if got != test.want || (err != nil) != (test.want == nil) {
			t.Errorf("convert(%q) = %#v, %v, want %#v", test.text, got, err, test.want)
		}
	}
}
