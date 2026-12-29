package openapi

import (
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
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
		"nullable nested":    `"in":"query","schema":{"anyOf":[{"type":"null"},{"type":"array","items":{"type":"array"}}]}`,
		"17 arrays":          `"in":"query","schema":{"type":"array","anyOf":[` + strings.Repeat(`{"items":{}},`, 16) + `{"items":{}}]}`,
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
		`{"type":"array","items":{"$ref":"#/components/schemas/Int"}}]},"Self":{"anyOf":[{"$ref":"#/components/schemas/Self"},` +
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
	nullable := func(schema string) string { return `{"anyOf":[` + schema + `,{"type":"null"}]}` }
	twoArrays := `{"anyOf":[` + list(`{"type":"integer"}`) + `,` + list(`{"type":"string"}`) + `]}`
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
		{"string of a branch without a type", `{"oneOf":[{"type":"integer"},{"pattern":"^[0-9]+$"}]}`, "x=12", "12", ""},
		{"items", list(flagOrSize), "x=true&x=10", []any{true, int64(10)}, ""},
		{"items read apart", list(codeOrZero), "x=123&x=0", []any{"123", int64(0)}, ""},
		{"item that matches nothing", list(flagOrSize), "x=10&x=30", nil, noMatch},
		{"nullable array", `{"anyOf":[` + list(idOrZero) + `,{"type":"null"}]}`, "x=" + id + "&x=0", []any{id, int64(0)}, ""},
		{"tuple", `{"type":"array","prefixItems":[` + flagOrSize + `,{"type":"string"}],"items":` + idOrZero + `}`,
			"x=10&x=10&x=0", []any{int64(10), "10", int64(0)}, ""},
		{"items of a nullable array read apart", nullable(list(codeOrZero)), "x=123&x=0", []any{"123", int64(0)}, ""},
		{"items of a nullable array that match nothing", nullable(list(codeOrZero)), "x=123&x=5", nil, noMatch},
		{"items under oneOf", `{"oneOf":[{"type":"null"},` + list(codeOrZero) + `]}`, "x=0&x=123", []any{int64(0), "123"}, ""},
		{"items under allOf", `{"type":"array","allOf":[` + nullable(list(codeOrZero)) + `,{"items":{"not":{"const":"123"}}}]}`,
			"x=0&x=124", []any{int64(0), "124"}, ""},
		{"items of a nullable tuple", nullable(`{"type":"array","prefixItems":[{"type":"integer"},{"type":"string"}],"items":` + codeOrZero + `}`),
			"x=1&x=42&x=123&x=0", []any{int64(1), "42", "123", int64(0)}, ""},
		{"first of two arrays", twoArrays, "x=1&x=2", []any{int64(1), int64(2)}, ""},
		{"second of two arrays", twoArrays, "x=1&x=a", []any{"1", "a"}, ""},
		{"array past int64 beside one of strings", twoArrays, "x=99999999999999999999", []any{"99999999999999999999"}, ""},
		{"arrays whose rules are combined", `{"allOf":[` + twoArrays + `,{"anyOf":[{"minItems":3},{"items":{"enum":["1","2"]}}]}]}`,
			"x=1&x=2", []any{"1", "2"}, ""},
		{"schema that leads back to itself", `{"$ref":"#/components/schemas/Self"}`, "x=1", []any{int64(1)}, ""},
		{"item past int64", nullable(list(`{"type":"integer","minimum":1}`)), "x=1&x=99999999999999999999", nil, "query x is out of range"},
		{"contains", `{"type":"array","items":{"type":["integer","string"]},"contains":{"type":"string"}}`,
			"x=5&x=a", []any{int64(5), "a"}, ""},
		{"unique items", `{"type":"array","items":{"type":["integer","string"]},"uniqueItems":true}`, "x=1&x=a", []any{int64(1), "a"}, ""},
		{"array values", `{"type":"array","items":{"type":["integer","string"]},"enum":[[1,"a"],[2]]}`, "x=1&x=a", []any{int64(1), "a"}, ""},
		{"branch whose values are no array", `{"anyOf":[{"enum":["a"]},{"const":5},` + list(`{"type":"integer"}`) + `]}`, "x=1", []any{int64(1)}, ""},
		{"value beside an array", `{"anyOf":[` + list(`{"type":"integer"}`) + `,{"const":"all"}]}`, "x=all", "all", ""},
		{"null beside any value", `{"anyOf":[{"const":null},{}]}`, "x=1", "1", ""},
		{"as many arrays as are supported", `{"type":"array","anyOf":[` + strings.Repeat(`{"items":{}},`, maxArrays-1) + `{"items":{}}]}`,
			"x=1", []any{"1"}, ""},
		{"array beside a value", `{"anyOf":[` + list(`{"type":"integer"}`) + `,{"const":"all"}]}`, "x=1", []any{int64(1)}, ""},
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

// The items of an array are read the same however many there are.
func TestParameterOfManyItems(t *testing.T) {
	const items = `{"anyOf":[{"type":"string","pattern":"^([0-9]{3})?$"},{"const":0}]}`
	const empty = 60_000
	c := parameterChecker(t, `"schema":{"type":"string"}`,
		`{"name":"x","in":"query","explode":false,"schema":{"type":"array","items":`+items+`}}`)
	r := httptest.NewRequest(http.MethodGet, "/?x=123,0"+strings.Repeat(",", empty), nil)

	got, err := c.request(r, map[string]string{"p": "a"})
	if err != nil {
		t.Fatalf("request() = %v", err)
	}

	values := got.query["x"].([]any)
	if len(values) != 2+empty || values[0] != "123" || values[1] != int64(0) || values[2] != "" {
		t.Errorf("x has %d items, starting with %#v", len(values), values[:3])
	}
}

// An item takes the first reading that its position accepts, and only prefixItems and items give a position
// its types. These arrays are valid only with another reading of an item.
func TestParameterReadingsAreNotCombined(t *testing.T) {
	const either = `"type":"array","items":{"type":["integer","string"]}`
	for name, schema := range map[string]string{
		"uniqueItems":   `{` + either + `,"uniqueItems":true}`,
		"not":           `{` + either + `,"not":{"items":{"type":"integer"}}}`,
		"contains":      `{` + either + `,"contains":{"type":"string"}}`,
		"maxContains":   `{` + either + `,"contains":{"type":"integer"},"maxContains":1}`,
		"contains type": `{"type":"array","contains":{"type":"integer"}}`,
		"enum":          `{` + either + `,"enum":[[1,"1"]]}`,
		"enum type":     `{"type":"array","enum":[[1,1]]}`,
	} {
		t.Run(name, func(t *testing.T) {
			c := parameterChecker(t, `"schema":{"type":"string"}`, `{"name":"x","in":"query","schema":`+schema+`}`)
			if _, err := c.request(httptest.NewRequest(http.MethodGet, "/?x=1&x=1", nil), map[string]string{"p": "a"}); err == nil {
				t.Error("request() succeeded, want a refusal")
			}
		})
	}
}

// Only prefixItems gives positions their own schemas: the list-form items of draft 7 is not loaded.
func TestListFormItemsAreRefused(t *testing.T) {
	schema := `{"$id":"urn:old","$schema":"http://json-schema.org/draft-07/schema#","type":"array","items":[{"type":"integer"}]}`
	_, problems := loadStrings(t, apiDocument(`{"/a":{"get":{"parameters":[{"name":"x","in":"query","schema":`+schema+`}]}}}`))
	if len(problems) != 1 || problems[0].Kind != ProblemInvalidDocument {
		t.Errorf("problems = %v, want one %s", problems, ProblemInvalidDocument)
	}
}

// Ways to read an array that differ in no rule for its items are one.
func TestArrayAlternativesWithTheSameItemsAreOne(t *testing.T) {
	schema := `{"type":"array","items":{"type":"integer"},"anyOf":[` + strings.Repeat(`{"minItems":9},`, 20) + `{"maxItems":2}]}`
	c := parameterChecker(t, `"schema":{"type":"string"}`, `{"name":"x","in":"query","schema":`+schema+`}`)
	got, err := c.request(httptest.NewRequest(http.MethodGet, "/?x=1", nil), map[string]string{"p": "a"})
	if want := []any{int64(1)}; err != nil || !reflect.DeepEqual(got.query["x"], want) {
		t.Errorf("request() = %v, %v, want x = %v", got, err, want)
	}
}

// An implied number must not round a fraction off where the schema asks for an integer.
func TestImpliedNumberDoesNotRoundToInteger(t *testing.T) {
	long := "1." + strings.Repeat("0", maxNumberLength) + "1"
	tests := []struct {
		p    position
		text string
		want any
	}{
		{position{named: integerKind, implied: numberKind}, "10.00000000000000000001", "10.00000000000000000001"},
		{position{implied: integerKind | numberKind}, "1e-400", "1e-400"},
		{position{implied: integerKind | numberKind}, long, long},
		{position{implied: integerKind | numberKind}, "1e19", 1e19},
		{position{implied: integerKind | numberKind}, "1.5", 1.5},
		{position{implied: numberKind}, "1.00000000000000000001", 1.0},
	}
	for _, test := range tests {
		got, err := test.p.readings(test.text)
		if err != nil || len(got) == 0 || got[0] != test.want {
			t.Errorf("readings(%q) = %#v, %v, want %#v first", test.text, got, err, test.want)
		}
	}
}

func TestLiteral(t *testing.T) {
	const both = integerKind | numberKind
	tests := []struct {
		k          kinds
		text       string
		want       any // nil for none
		outOfRange bool
	}{
		{integerKind, "-9223372036854775808", int64(math.MinInt64), false},
		{integerKind, "1.0", int64(1), false},
		{integerKind, "1.5", nil, false},
		{integerKind, "9007199254740993.0", int64(9007199254740993), false},
		{integerKind, "-0.0", int64(0), false},
		{integerKind, "1.00000000000000000001", nil, false},
		{integerKind, "1e-400", nil, false},
		{integerKind, "1e-1000", nil, true},
		{integerKind, "1." + strings.Repeat("0", maxNumberLength), nil, true},
		{both, "1." + strings.Repeat("0", maxNumberLength), 1.0, false},
		{integerKind, "01", nil, false},
		{integerKind, "+1", nil, false},
		{integerKind, " 1", nil, false},
		{integerKind, "1 ", nil, false},
		{integerKind, "0x1", nil, false},
		{integerKind, "", nil, false},
		{integerKind, "1e19", nil, true},
		{integerKind, "1e999", nil, true},
		{integerKind, "-9223372036854775809", nil, true},
		{both, "9223372036854775808", 9223372036854775808.0, false},
		{numberKind, "1e999", nil, false},
		{numberKind, "NaN", nil, false},
		{booleanKind, "TRUE", nil, false},
		{booleanKind, "false", false, false},
	}
	for _, test := range tests {
		got, err := test.k.literal(test.text)
		if got != test.want || (err != nil) != test.outOfRange {
			t.Errorf("literal(%q) = %#v, %v, want %#v", test.text, got, err, test.want)
		}
	}
}

// A number of a parameter is judged as written, then as the float64 the handler gets.
func TestRoundedParameters(t *testing.T) {
	zeros := strings.Repeat("0", maxNumberLength)
	most := strings.Repeat("0", 898) + "1" // after "1.", as many digits as are compared of a long number
	tests := []struct {
		name, schema, query string
		want                any
		message             string
	}{
		{"to an exclusive bound", `{"type":"number","exclusiveMinimum":0}`, "1e-400", nil, "query x must be greater than 0"},
		{"to a multiple", `{"type":"number","multipleOf":3}`, "3.00000000000000000001", nil, "query x must be a multiple of 3"},
		{"from a multiple", `{"type":"number","multipleOf":3}`, "9007199254740993", nil, "query x must be a multiple of 3"},
		{"within the bounds", `{"type":"number","minimum":0}`, "0.10000000000000000001", 0.1, ""},
		{"held but printed shorter", `{"type":"number","multipleOf":1024}`, "1152921504606846976", 1152921504606846976.0, ""},
		{"an integer is held", `{"type":"integer","multipleOf":3}`, "9007199254740993", int64(9007199254740993), ""},
		{"the largest integer", `{"type":"integer","maximum":9223372036854775807}`, "9223372036854775807", int64(math.MaxInt64), ""},
		{"the next reading", `{"type":["number","string"],"not":{"const":1}}`, "1.00000000000000000001", "1.00000000000000000001", ""},
		{"items", `{"type":"array","items":{"type":"number"},"uniqueItems":true}`, "0.1&x=0.10000000000000000001", nil,
			"query x must not have duplicate items"},
		{"items as written", `{"type":"array","items":{"type":"number"}}`, "0.1&x=0.30000000000000000001", []any{0.1, 0.3}, ""},
		{"a long fraction over a bound", `{"type":"number","maximum":1}`, "1." + zeros + "1", nil, "query x must be at most 1"},
		{"a long fraction that is no multiple", `{"type":"number","multipleOf":1}`, "-1." + zeros + "1", nil, "query x must be a multiple of 1"},
		{"a long number below a bound", `{"type":"number","maximum":3}`, "2." + strings.Repeat("3", maxNumberLength), 2.3333333333333335, ""},
		{"a long number that is held", `{"type":"number","const":1}`, "1." + zeros, 1.0, ""},
		{"900 digits that a bound has too", `{"type":"number","maximum":1.` + most + `}`, "1." + most + zeros, 1.0, ""},
		{"a tiny one", `{"type":"number","minimum":0}`, "1e-1000000000", 0.0, ""},
		{"a tiny negative one", `{"type":"number","minimum":0}`, "-1e-1000000000", nil, "query x must be at least 0"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c := parameterChecker(t, `"schema":{"type":"string"}`, `{"name":"x","in":"query","schema":`+test.schema+`}`)
			got, err := c.request(httptest.NewRequest(http.MethodGet, "/?x="+test.query, nil), map[string]string{"p": "a"})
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

// An array with more items than its schemas allow is refused before any of them is judged.
func TestArrayOverItsLimitJudgesNoItem(t *testing.T) {
	list := func(rules string) string { return `{"type":"array","items":{"pattern":"p"},` + rules + `}` }
	const three, matches = "x=a&x=b&x=c", 3
	tests := []struct {
		name, schema string
		matches      int    // how many items are judged at least, 0 for none
		message      string // "" when it is served
	}{
		{"within", list(`"maxItems":3`), matches, ""},
		{"over", list(`"maxItems":2`), 0, "query x must have at most 2 items"},
		{"over in another schema", list(`"allOf":[{"maxItems":2}]`), 0, "query x must have at most 2 items"},
		{"over the longest of an enum", list(`"enum":[["a"],["a","b"],"a"]`), 0, "query x must have at most 2 items"},
		{"over the empty array of an enum", list(`"enum":[[]]`), 0, "query x must have at most 0 items"},
		{"over a const", list(`"const":["a"],"maxItems":9`), 0, "query x must have at most 1 items"},
		{"choices with the same items allow the most of them", list(`"anyOf":[{"maxItems":1},{"maxItems":3},{"maxItems":2}]`), matches, ""},
		{"over every choice", list(`"anyOf":[{"maxItems":1},{"maxItems":2}]`), 0, "query x must have at most 2 items"},
		{"the choice that allows them", `{"anyOf":[` + list(`"maxItems":1`) + `,{"type":"array","items":{"type":"string"}}]}`, 0, ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c := parameterChecker(t, `"schema":{"type":"string"}`, `{"name":"x","in":"query","schema":`+test.schema+`}`)
			var texts []string
			for _, s := range append(slices.Clone(c.params[1].schema.AnyOf), c.params[1].schema) {
				if s.Items2020 != nil && s.Items2020.If.Pattern != nil {
					s.Items2020.If.Pattern = recordingPattern{&texts}
				}
			}
			_, err := c.request(httptest.NewRequest(http.MethodGet, "/?"+three, nil), map[string]string{"p": "a"})
			if test.message != "" {
				wantFields(t, err, test.message)
			} else if err != nil {
				t.Errorf("request() = %v, want it served", err)
			}
			if len(texts) < test.matches || test.matches == 0 && len(texts) > 0 {
				t.Errorf("matched %q", texts)
			}
		})
	}
}

func TestAnArrayThatNoSchemaAllowsIsRefused(t *testing.T) {
	c := parameterChecker(t, `"schema":{"type":"string"}`,
		`{"name":"x","in":"query","schema":{"type":["array","string"],"enum":["a"]}}`)
	r := func(query string) *http.Request { return httptest.NewRequest(http.MethodGet, "/?"+query, nil) }
	if got, err := c.request(r("x=a"), map[string]string{"p": "a"}); err != nil || got.query["x"] != "a" {
		t.Errorf("request() = %v, %v, want the string", got, err)
	}
	_, err := c.request(r("x=a&x=a"), map[string]string{"p": "a"})
	wantFields(t, err, "query x must be one of the allowed values")
}

func TestAStringWithACommaIsNoValueOfWhatCanBeAnArray(t *testing.T) {
	c := parameterChecker(t, `"schema":{"type":"string"}`,
		`{"name":"x","in":"query","schema":{"type":["array","string"],"items":{"type":"string"},"minItems":2}}`)
	r := func(query string) *http.Request { return httptest.NewRequest(http.MethodGet, "/?x="+query, nil) }
	if got, err := c.request(r("a"), map[string]string{"p": "a"}); err != nil || got.query["x"] != "a" {
		t.Errorf("request() = %v, %v, want the string", got, err)
	}
	_, err := c.request(r("a%2Cb"), map[string]string{"p": "a"})
	wantFields(t, err, "query x must have at least 2 items")
}
