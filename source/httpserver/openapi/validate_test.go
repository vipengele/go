package openapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"iter"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
	"go.vipengele.org/commons/logging"
	"go.vipengele.org/commons/logging/logtest"
	"go.vipengele.org/commons/securityctx"
	"go.vipengele.org/httpserver"
)

// wantFields expects a 400 Rejection with these errors, each written "in path message".
func wantFields(t *testing.T, err error, want ...string) {
	t.Helper()
	var rejection *httpserver.Rejection
	if !errors.As(err, &rejection) || rejection.Status != http.StatusBadRequest || rejection.Code != httpserver.CodeBadRequest {
		t.Fatalf("error = %v, want a 400 bad_request", err)
	}
	var got []string
	for _, f := range rejection.Errors {
		got = append(got, f.In+" "+f.Path+" "+f.Message)
	}
	if !slices.Equal(got, want) {
		t.Errorf("errors = %q, want %q", got, want)
	}
}

func checkerOf(t *testing.T, doc string) *checker {
	t.Helper()
	checkers, operations, problems := compileStrings(t, doc)
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	return checkers[operations[0]]
}

// locatedFailure is a failure with the location of the value it is about.
type locatedFailure struct {
	location []string
	failure
}

// failuresOf returns every failure check visits.
func failuresOf(schema *jsonschema.Schema, value any) []locatedFailure {
	var all []locatedFailure
	check(schema, value, func(location []string, failures iter.Seq[failure]) {
		location = slices.Clone(location)
		for f := range failures {
			all = append(all, locatedFailure{location, f})
		}
	})
	return all
}

func TestBodyErrors(t *testing.T) {
	const schema = `{"type":"object","required":["a","b"],"additionalProperties":false,"properties":{
		"a":{},"b":{},
		"a/~":{"type":"integer"},
		"list":{"type":"array","items":{"allOf":[{"type":"integer"},{"minimum":1}]}},
		"any":{"anyOf":[{"type":"integer"},{"type":"boolean"}]},
		"one":{"oneOf":[{"type":"integer"},{"minimum":0}]},
		"closed":{"allOf":[{"properties":{"x":{}}}],"unevaluatedProperties":false},
		"names":{"propertyNames":{"maxLength":1}},
		"twice":{"allOf":[{"type":"string"},{"type":"string"}]},
		"both":{"allOf":[{"additionalProperties":false},{"required":["r"]}]},
		"empty":{"items":{"minItems":1}},
		"never":false}}`
	tests := []struct {
		name, body string
		want       []string
	}{
		{"missing", `{}`, []string{`body  is missing the property "a"`, `body  is missing the property "b"`}},
		{"each undeclared property", `{"a":1,"b":1,"z":1,"y":1}`, []string{"body /y is not allowed", "body /z is not allowed"}},
		{"leaves, by pointer", `{"a":1,"b":1,"a/~":"s","list":[1,0,"s"]}`, []string{
			"body /a~1~0 must be integer", "body /list/1 must be at least 1", "body /list/2 must be integer",
		}},
		{"alternatives", `{"a":1,"b":1,"any":"s","one":1}`, []string{
			"body /any must match an allowed schema", "body /one must match exactly one allowed schema",
		}},
		{"unevaluated and names", `{"a":1,"b":1,"closed":{"x":1,"w":1},"names":{"long":1},"never":1}`, []string{
			"body /closed/w is not allowed", "body /names has an invalid property name", "body /never is not allowed",
		}},
		{"an undeclared property and a missing one", `{"a":1,"b":1,"both":{"q":1}}`, []string{
			"body /both is missing the property \"r\"", "body /both/q is not allowed",
		}},
		{"each empty array", `{"a":1,"b":1,"empty":[[],[]]}`, []string{
			"body /empty/0 must have at least 1 items", "body /empty/1 must have at least 1 items",
		}},
		{"no duplicate", `{"a":1,"b":1,"twice":1}`, []string{"body /twice must be string"}},
		{"huge exponent", `{"a":1,"b":1,"list":[1,1e1000000000]}`, []string{"body /list/1 is out of range"}},
		{"long fraction", `{"a":1,"b":1,"list":[1,1.` + strings.Repeat("0", maxNumberLength) + `1]}`, []string{"body /list/1 is out of range"}},
		{"long integer", `{"a":1,"b":1,"list":[1,1` + strings.Repeat("0", maxNumberLength) + `]}`, []string{"body /list/1 is out of range"}},
	}
	c := checkerOf(t, postSchema(schema))
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/a", strings.NewReader(test.body))
			r.Header.Set("Content-Type", "application/json")
			_, err := c.request(r, nil)
			wantFields(t, err, test.want...)
		})
	}
}

// The search for an out-of-range number allocates in proportion to the body, however long the keys
// above its values are. A key too long for a path leaves the error at the value holding it.
func TestHugeNumberUnderALongKey(t *testing.T) {
	const length = 10_000
	key := strings.Repeat("k", length)
	list := slices.Repeat([]any{json.Number("0")}, length)
	list = append(list, json.Number("1e1000000000"))
	document := map[string]any{key: list}

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	invalid := checkBody(nil, document)
	runtime.ReadMemStats(&after)

	want := []httpserver.FieldError{{In: "body", Message: "is out of range"}}
	if !slices.Equal(invalid, want) {
		t.Errorf("errors = %v, want %v", invalid, want)
	}
	// A pointer built for each element takes length*length bytes, ten times this bound.
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > length*length/10 {
		t.Errorf("allocated %d bytes for a body of about %d", allocated, 3*length)
	}
}

// A request lists a bounded number of errors, the same ones every time, with bounded paths.
func TestErrorsAreBounded(t *testing.T) {
	const items = 2000
	zeros := "[0" + strings.Repeat(",0", items-1) + "]"
	long := strings.Repeat("k", 100_000)

	// The first paths in the order of their tokens.
	indices := make([]string, items)
	for i := range indices {
		indices[i] = strconv.Itoa(i)
	}
	slices.Sort(indices)
	var flat []string
	for _, i := range indices[:maxErrors] {
		flat = append(flat, "body /"+i+" must be string")
	}

	var query []string
	var names []string
	for i := range 2 * maxErrors {
		names = append(names, "u"+strconv.Itoa(i))
	}
	undeclared := strings.Join(names, "&")
	slices.Sort(names)
	for _, name := range names[:maxErrors] {
		query = append(query, "query "+name+" is not a declared parameter")
	}

	// All but one error is of a, so of the two of z the first in the order is listed, although found last.
	lacked := make([]string, maxErrors-1)
	var last []string
	for i := range lacked {
		lacked[i] = strconv.Quote("p" + strconv.Itoa(100+i))
		last = append(last, "body /a is missing the property "+lacked[i])
	}
	last = append(last, "body /z must be one of the allowed values")
	lastTwice := `{"allOf":[{"properties":{"a":{"required":[` + strings.Join(lacked, ",") + `]},"z":{"type":"string"}}},
		{"properties":{"z":{"enum":["s"]}}}]}`

	const list = `{"type":"array","items":{"type":"string"}}`
	const lists = `{"type":"object","additionalProperties":` + list + `}`
	const closed = `{"type":"object","additionalProperties":{"type":"object","additionalProperties":false}}`
	tests := []struct {
		name, schema, target, body string
		want                       []string
	}{
		{"many items", list, "/a", zeros, flat},
		{"many items under a long key", lists, "/a", `{"` + long + `":` + zeros + `}`, []string{"body  must be string"}},
		{"a long undeclared property", closed, "/a", `{"a":{"` + long + `":0}}`, []string{"body /a is not allowed"}},
		{"two errors of the last value", lastTwice, "/a", `{"a":{},"z":0}`, last},
		{"many undeclared query parameters", list, "/a?" + undeclared, zeros, query},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, test.target, strings.NewReader(test.body))
			r.Header.Set("Content-Type", "application/json")
			_, err := checkerOf(t, postSchema(test.schema)).request(r, nil)
			wantFields(t, err, test.want...)
		})
	}
}

// The errors of a body are ordered by whole tokens, the name of an undeclared property being the last
// one of its path, and the same ones are listed however many properties are undeclared.
func TestUndeclaredPropertiesAreOrderedByPath(t *testing.T) {
	const integer = `{"type":"integer"}`
	c := checkerOf(t, postSchema(`{"properties":{"x":{"additionalProperties":false,
		"properties":{"b":{"properties":{"c":`+integer+`}},"b!":`+integer+`,"y":`+integer+`}},"x!":`+integer+`}}`))
	const wrong = `"b":{"c":""},"b!":"","y":""`
	many := make([]string, 0, 2*maxErrors)
	var listed []string
	for i := range 2 * maxErrors {
		name := "u" + strconv.Itoa(1000+i)
		many = append(many, `"`+name+`":0`)
		listed = append(listed, "body /x/"+name+" is not allowed")
	}
	before := []string{"body /x/a is not allowed", "body /x/b/c must be integer", "body /x/b! must be integer"}
	tests := []struct {
		name, body string
		want       []string
	}{
		{"among wrong members", `{"x!":"","x":{"z":0,"a":0,"bb":0,` + wrong + `}}`, append(slices.Clone(before),
			"body /x/bb is not allowed", "body /x/y must be integer", "body /x/z is not allowed", "body /x! must be integer")},
		{"more than are listed", `{"x!":"","x":{"a":0,` + strings.Join(many, ",") + `,` + wrong + `}}`,
			append(slices.Clone(before), listed[:maxErrors-len(before)]...)},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/a", strings.NewReader(test.body))
			r.Header.Set("Content-Type", "application/json")
			_, err := c.request(r, nil)
			wantFields(t, err, test.want...)
		})
	}
}

// Each further failure of a body allocates little, however deep the value it is about and however many
// others that value has.
func TestFailuresOfManyNames(t *testing.T) {
	const levels = 49 // each an object and an array
	const required = 40
	lacked := make([]string, required)
	var missing []string
	for i := range lacked {
		lacked[i] = strconv.Quote("p" + strconv.Itoa(10+i))
	}
	for _, path := range []string{"/0", "/1", "/10"} {
		for _, name := range lacked {
			missing = append(missing, "body "+path+" is missing the property "+name)
		}
	}
	var undeclared []string
	for i := range maxErrors {
		undeclared = append(undeclared, "body "+strings.Repeat("/or/0", levels)+"/"+strconv.Itoa(10_000+i)+" is not allowed")
	}
	tests := []struct {
		name, schema string
		body         func(count int) string
		count        int
		failures     int // for each of count
		bytes        int // the most a further failure allocates, under half of what holding it with its path takes
		want         []string
	}{
		{"undeclared in a deep object", `{"properties":{"or":{"items":{"$ref":"#` + nestedSchema + `"}}},"additionalProperties":false}`,
			func(count int) string {
				members := make([]string, count)
				for i := range members {
					members[i] = `"` + strconv.Itoa(10_000+i) + `":0`
				}
				return strings.Repeat(`{"or":[`, levels) + "{" + strings.Join(members, ",") + "}" + strings.Repeat("]}", levels)
			}, 2000, 1, 2500, undeclared},
		{"required of many objects", `{"items":{"required":[` + strings.Join(lacked, ",") + `]}}`,
			func(count int) string { return "[{}" + strings.Repeat(",{}", count-1) + "]" },
			2000, required, 400, missing[:maxErrors]},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c := checkerOf(t, postSchema(test.schema))
			allocated := func(count int) int {
				r := httptest.NewRequest(http.MethodPost, "/a", strings.NewReader(test.body(count)))
				r.Header.Set("Content-Type", "application/json")
				var before, after runtime.MemStats
				runtime.ReadMemStats(&before)
				_, err := c.request(r, nil)
				runtime.ReadMemStats(&after)
				wantFields(t, err, test.want...)
				return int(after.TotalAlloc - before.TotalAlloc)
			}
			// The difference leaves out what the listed errors take.
			each := (allocated(2*test.count) - allocated(test.count)) / (test.count * test.failures)
			if each > test.bytes {
				t.Errorf("allocated %d bytes for each further failure, want at most %d", each, test.bytes)
			}
		})
	}
}

// nestedSchema is the pointer of the schema of a postSchema document, for one that refers to itself.
const nestedSchema = "/paths/~1a/post/requestBody/content/application~1json/schema"

// namesSchema is a recursive map whose names have at most one character.
const namesSchema = `{"type":"object","propertyNames":{"maxLength":1},"additionalProperties":{"$ref":"#` + nestedSchema + `"}}`

// nest puts inner under levels objects that each hold it as name.
func nest(name, inner string, levels int) string {
	return strings.Repeat(`{"`+name+`":`, levels) + inner + strings.Repeat("}", levels)
}

// check lists the errors of an invalid body and accepts a valid one, whatever its size and depth. A
// request does the same within maxDepth, and a response deeper than maxResponseDepth is refused.
func TestLargeBodies(t *testing.T) {
	const integers = `{"type":"array","items":{"type":"integer"}}`
	const values = 100_000
	const levels = 5000
	const objects = 5000
	list := func(value string, count int) string {
		return "[" + strings.TrimSuffix(strings.Repeat(value+",", count), ",") + "]"
	}
	holders := func(name string) string {
		members := make([]string, objects)
		for i := range members {
			members[i] = `"` + string(rune(0x4e00+i)) + `":{"` + name + `":{}}`
		}
		return nest("a", "{"+strings.Join(members, ",")+"}", levels)
	}
	const names = "propertyNames at " + nestedSchema + "/propertyNames"
	tests := []struct {
		name, schema, body string
		failures           int    // 0 when the body is valid
		refused            string // of the response, for an invalid body
		deep               bool   // past maxDepth and maxResponseDepth, which only check takes
		allocated          uint64 // the most bytes a check takes, 0 when not checked
	}{
		// One location copied for each wrong value takes eight times these bounds.
		{"a refused name at every level", namesSchema, nest("aa", "{}", levels), levels, names, true, 16 * levels * levels / 2 / 8},
		{"refused names in many deep objects", namesSchema, holders("AA"), objects, names, true, 16 * levels * objects / 8},
		{"many wrong values", integers, list(`""`, values), values,
			"type at /paths/~1a/post/responses/200/content/application~1json/schema/items", false, 0},
		{"valid and deep", namesSchema, nest("a", "{}", 9998), 0, "", true, 0},
		{"valid, many and deep", namesSchema, holders("A"), 0, "", true, 0},
		{"valid and many", integers, list("0", values), 0, "", false, 0},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c := checkerOf(t, postSchema(test.schema))
			document, err := decodeJSON([]byte(test.body))
			if err != nil {
				t.Fatal(err)
			}
			allocated := func(run func()) {
				t.Helper()
				var before, after runtime.MemStats
				runtime.ReadMemStats(&before)
				run()
				runtime.ReadMemStats(&after)
				if got := after.TotalAlloc - before.TotalAlloc; test.allocated > 0 && got > test.allocated {
					t.Errorf("allocated %d bytes for a body of %d, want at most %d", got, len(test.body), test.allocated)
				}
			}
			failures := 0
			allocated(func() {
				check(c.body.content["application/json"], document, func(_ []string, found iter.Seq[failure]) {
					for range found {
						failures++
					}
				})
			})
			if failures != test.failures {
				t.Errorf("check() = %d failures, want %d", failures, test.failures)
			}
			if !test.deep {
				r := httptest.NewRequest(http.MethodPost, "/a", strings.NewReader(test.body))
				r.Header.Set("Content-Type", "application/json")
				listed := 0
				if _, err := c.request(r, nil); err != nil {
					listed = len(err.(*httpserver.Rejection).Errors)
				}
				if want := min(test.failures, maxErrors); listed != want {
					t.Errorf("request() lists %d errors, want %d", listed, want)
				}
			}
			w := c.response(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/a", nil))
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, test.body)
			got, want := "", ""
			allocated(func() {
				if err := w.finish(); err != nil {
					got = err.Error()
				}
			})
			switch {
			case test.deep:
				want = "openapi: response refused: depth"
			case test.failures > 0:
				want = "openapi: response refused: " + test.refused
			}
			if got != want {
				t.Errorf("finish() = %q, want %q", got, want)
			}
		})
	}
}

// While an invalid body is checked, what is held for each value or name judged so far is small, whatever
// its schema states and however deep it is.
func TestWhatIsHeldForAnInvalidBody(t *testing.T) {
	const elements = 4000
	const each = 250 // the most bytes held for an element
	repeat := func(count int, part string) string {
		parts := make([]string, count)
		for i := range parts {
			parts[i] = strings.ReplaceAll(part, "#", strconv.Itoa(i))
		}
		return strings.Join(parts, ",")
	}
	variants := repeat(50, `{"type":"object","required":["t","a#"],"properties":{"t":{"const":"k#"}}}`)
	list := func(element string, levels int) string {
		return strings.Repeat("[", levels) + strings.Repeat(element+",", elements) + `"last"` + strings.Repeat("]", levels)
	}
	const self = `{"$ref":"#` + nestedSchema + `"}`
	closed := repeat(50, `{"title":"#","additionalProperties":false}`)
	tests := []struct {
		name, applied, schema, body string // applied is the keyword that applies the schema to an element
	}{
		{"any of many variants", "items", `{"anyOf":[` + variants + `]}`, list(`{"t":0}`, 1)},
		{"one of many variants", "items", `{"oneOf":[` + variants + `]}`, list(`{"t":0}`, 1)},
		{"variants of a contained value", "contains", `{"anyOf":[` + variants + `]}`, list(`{"t":0}`, 1)},
		{"many required names", "items", `{"required":[` + repeat(200, `"p#"`) + `]}`, list(`{}`, 1)},
		{"many rules", "items", `{"allOf":[` + repeat(50, `{"multipleOf":1#7}`) + `]}`, list(`1`, 1)},
		{"deep", "items", `false`, list(`0`, maxDepth)},
		{"names undeclared by any of many variants", "items",
			`{"anyOf":[` + closed + `,{"properties":{"last":` + self + `},"additionalProperties":false}]}`,
			`{"last":"last",` + repeat(elements, `"n#":0`) + `}`},
		{"names undeclared by one of many variants", "items",
			`{"oneOf":[` + closed + `,{"properties":{"last":` + self + `},"additionalProperties":false}]}`,
			`{"last":"last",` + repeat(elements, `"n#":0`) + `}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c := checkerOf(t, postSchema(`{"if":{"type":"array"},"then":{"`+test.applied+`":`+self+`},"else":`+test.schema+`}`))
			schema := c.body.content["application/json"]
			document, err := decodeJSON([]byte(test.body))
			if err != nil {
				t.Fatal(err)
			}
			live := func() uint64 {
				var stats runtime.MemStats
				runtime.GC()
				runtime.ReadMemStats(&stats)
				return stats.HeapAlloc
			}
			// The format of a value is judged first, so at the last element all others have been, both for the
			// verdict and to list the errors.
			var most uint64
			reached := 0
			schema.Format = &jsonschema.Format{Validate: func(value any) error {
				if value == "last" {
					reached++
					most = max(most, live())
				}
				return nil
			}}

			before := live()
			invalid := checkBody(schema, document)

			if len(invalid) == 0 || reached < 2 {
				t.Fatalf("%d errors, last element judged %d times, want both a verdict and a listing", len(invalid), reached)
			}
			if held := int64(most) - int64(before); held > elements*each {
				t.Errorf("held %d bytes for each element, want at most %d", held/elements, each)
			}
		})
	}
}

// An invalid body of tens of thousands of values has its errors listed.
func TestManyWrongValuesAreListed(t *testing.T) {
	const values = 50_000
	c := checkerOf(t, postSchema(`{"type":"array","items":{"type":"string"}}`))
	document := slices.Repeat([]any{json.Number("0")}, values)
	if got := failuresOf(c.body.content["application/json"], document); len(got) != values {
		t.Errorf("%d failures, want %d", len(got), values)
	}
}

// librarySchema compiles the schema of the body of POST /a as the library does, without what prepare
// changes. A value of the format "regex" is accepted, as compile has it.
func librarySchema(t *testing.T, raw any) *jsonschema.Schema {
	t.Helper()
	compiler := jsonschema.NewCompiler()
	compiler.AssertFormat()
	compiler.UseRegexpEngine(func(pattern string) (jsonschema.Regexp, error) {
		compiled, _ := regexp.Compile(pattern)
		return compiled, nil
	})
	if err := compiler.AddResource("openapi://document/0", raw); err != nil {
		t.Fatal(err)
	}
	return compiler.MustCompile("openapi://document/0#" + nestedSchema)
}

// libraryFailures returns the failures of an error that holds those of every value within.
func libraryFailures(err *jsonschema.ValidationError) []locatedFailure {
	var all []locatedFailure
	switch err.ErrorKind.(type) {
	case *kind.Schema, *kind.Group, *kind.Reference, *kind.AllOf:
		for _, cause := range err.Causes {
			all = append(all, libraryFailures(cause)...)
		}
	default:
		eachFailure(err, func(f failure) bool {
			all = append(all, locatedFailure{err.InstanceLocation, f})
			return true
		})
	}
	return all
}

// check accepts exactly the values the library accepts, and finds in the others the failures the
// library does.
func TestCheckAgreesWithTheLibrary(t *testing.T) {
	const self = `{"$ref":"#` + nestedSchema + `"}`
	tests := []struct {
		name, schema     string
		accepts, refuses string // a value of each verdict, "" where there is none
	}{
		{"true", `true`, `1`, ``},
		{"false", `false`, ``, `1`},
		{"empty", `{}`, `1`, ``},
		{"type", `{"type":"integer"}`, `1.0`, `1.5`},
		{"enum", `{"enum":[1,{"a":[1]}]}`, `{"a":[1.0]}`, `{"a":[2]}`},
		{"const", `{"const":null}`, `null`, `0`},
		{"number", `{"minimum":1,"multipleOf":0.5}`, `1.5`, `1.2`},
		{"string", `{"minLength":2,"pattern":"^a"}`, `"ab"`, `"b"`},
		{"asserted format", `{"format":"email"}`, `"a@b.c"`, `"a"`},
		{"annotated format", `{"format":"regex"}`, `"("`, ``},
		{"object", `{"required":["a"],"properties":{"a":{"type":"integer"}},"patternProperties":{"^b":false},"additionalProperties":{"type":"string"}}`,
			`{"a":1,"c":"s"}`, `{"a":1,"b":1}`},
		{"dependencies", `{"dependentRequired":{"a":["b"]},"dependentSchemas":{"b":{"maxProperties":2}}}`, `{"a":1,"b":1}`, `{"a":1}`},
		{"array", `{"prefixItems":[{"type":"integer"}],"items":{"type":"string"},"uniqueItems":true}`, `[1,"a"]`, `[1,"a","a"]`},
		{"contains", `{"contains":{"type":"integer"},"minContains":2,"maxContains":3}`, `[1,"a",2]`, `[1,"a"]`},
		{"all, any and one", `{"allOf":[{"type":["integer","string"]}],"anyOf":[{"minimum":2},{"type":"string"}],"oneOf":[{"maximum":5},{"minimum":4}]}`,
			`3`, `4`},
		{"not", `{"not":{"type":"integer"}}`, `"a"`, `1`},
		{"condition", `{"if":{"type":"integer"},"then":{"minimum":2},"else":{"type":"string"}}`, `"a"`, `1`},
		{"unevaluated properties", `{"anyOf":[{"required":["a"],"properties":{"a":{"type":"integer"}}},{"properties":{"b":true}}],
			"if":{"required":["c"]},"then":{"properties":{"c":true}},"unevaluatedProperties":false}`, `{"a":1,"b":1,"c":1}`, `{"a":"s","b":1}`},
		{"unevaluated items", `{"anyOf":[{"prefixItems":[{"type":"integer"}]},{"prefixItems":[true,{"type":"string"}]}],"contains":{"const":9},
			"unevaluatedItems":false}`, `[1,"a",9]`, `[1,2,9]`},
		{"names", `{"propertyNames":{"maxLength":1}}`, `{"a":1}`, `{"aa":1}`},
		{"names of an alternative", `{"anyOf":[{"propertyNames":{"maxLength":1},"properties":{"a":true}},{"properties":{"aa":true}}],"unevaluatedProperties":false}`,
			`{"aa":1}`, `{"a":1,"aa":1}`},
		{"recursive", `{"type":["object","integer"],"propertyNames":{"maxLength":1},"additionalProperties":` + self + `}`, `{"a":{"a":1}}`, `{"a":{"a":"s"}}`},
		{"nested", `{"$defs":{"P":{"required":["x"],"properties":{"x":{"type":"integer"}}}},"allOf":[{"properties":{"a":{"$ref":"#` + nestedSchema + `/$defs/P"}}}],
			"properties":{"b":{"items":{"properties":{"c":{"minimum":2}},"unevaluatedProperties":false}}},"unevaluatedProperties":{"type":"string"}}`,
			`{"a":{"x":1},"b":[{"c":2}],"d":"s"}`, `{"a":{"x":""},"b":[{"c":1,"e":1},{"c":1}],"d":1}`},
		{"a cycle on one value", `{"allOf":[` + self + `]}`, ``, `1`},
		{"a cycle some values enter", `{"anyOf":[{"type":"integer"},` + self + `]}`, `1`, `"a"`},
		{"draft 7", `{"$id":"urn:old","$schema":"http://json-schema.org/draft-07/schema#","additionalProperties":{"type":"integer"}}`,
			`{"a":1}`, `{"a":"s"}`},
		{"draft 7 arrays and dependencies", `{"$id":"urn:old","$schema":"http://json-schema.org/draft-07/schema#",
			"properties":{"l":{"items":[{"type":"integer"}],"additionalItems":{"type":"string"}}},
			"dependencies":{"a":["b"],"c":{"properties":{"d":{"type":"integer"}}}}}`,
			`{"l":[1,"a"]}`, `{"l":["a",1],"a":1,"c":1,"d":""}`},
	}
	values := map[string]any{}
	for _, test := range tests {
		for _, text := range []string{test.accepts, test.refuses} {
			if text == "" {
				continue
			}
			value, err := decodeJSON([]byte(text))
			if err != nil {
				t.Fatalf("%s: %v", text, err)
			}
			values[text] = value
		}
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Stated once in the document, so that it can have an $id.
			doc := func(schema string) string {
				return apiDocument(`{"/a":{"post":{"requestBody":{"content":{"application/json":{"schema":` + schema + `}}}}}}`)
			}
			// The loader refuses keywords of older drafts, so only the compilers are given the schema.
			operations, _ := loadStrings(t, doc(`{}`))
			raw, err := decodeJSON([]byte(doc(test.schema)))
			if err != nil {
				t.Fatal(err)
			}
			operations[0].raw = raw
			checkers, problems := compile(operations)
			if len(problems) > 0 {
				t.Fatalf("problems: %v", problems)
			}
			schema := checkers[operations[0]].body.content["application/json"]
			library := librarySchema(t, raw)
			found := func(failures []locatedFailure) []string {
				var all []string
				for _, f := range failures {
					text := pointerOf(f.location) + " " + f.keyword + " " + f.text()
					if f.property != nil {
						text += " " + *f.property
					}
					all = append(all, text)
				}
				slices.Sort(all)
				return slices.Compact(all) // the library reports each refused name of an object
			}
			for text, value := range values {
				var want []string
				err := library.Validate(value)
				if err != nil {
					want = found(libraryFailures(err.(*jsonschema.ValidationError)))
				}
				if text == test.accepts && err != nil || text == test.refuses && err == nil {
					t.Errorf("%s: the library's verdict is %v", text, err)
				}
				if got := found(failuresOf(schema, value)); !slices.Equal(got, want) {
					t.Errorf("%s: failures = %q, want %q", text, got, want)
				}
			}
		})
	}
}

// Whether this schema accepts a value depends on where in its cycle the value enters it, so a listing
// can find nothing wrong with a value that is refused. It is refused all the same.
func TestRefusedWithoutAFailure(t *testing.T) {
	c := checkerOf(t, postSchema(`{"not":{"not":{"$ref":"#`+nestedSchema+`"}}}`))
	r := httptest.NewRequest(http.MethodPost, "/a", strings.NewReader("1"))
	r.Header.Set("Content-Type", "application/json")
	_, err := c.request(r, nil)
	wantFields(t, err, "body  does not match its schema")
}

// A keyword with schemas that replaceMembers, replaceInPlace and copyOf do not know has the library hold every error of
// the values it applies to.
func TestEveryKeywordWithSchemasIsKnown(t *testing.T) {
	known := []string{
		"Ref", "Not", "AllOf", "AnyOf", "OneOf", "If", "Then", "Else", "PropertyNames", "Properties", "PatternProperties",
		"AdditionalProperties", "Dependencies", "DependentSchemas", "UnevaluatedProperties", "Contains", "Items",
		"AdditionalItems", "PrefixItems", "Items2020", "UnevaluatedItems",
		"RecursiveRef", "DynamicRef", // no document with one is loaded
		"ContentSchema",                                                                                                  // not asserted
		"Const", "Default", "Examples", "Extensions", "Format", "ContentEncoding", "ContentMediaType", "Enum", "Pattern", // hold none
	}
	var holds func(reflect.Type) bool
	holds = func(of reflect.Type) bool {
		switch of.Kind() {
		case reflect.Interface, reflect.Struct:
			return true
		case reflect.Pointer, reflect.Slice, reflect.Map:
			return of.Elem().PkgPath() != "math/big" && holds(of.Elem())
		}
		return false
	}
	for field := range reflect.TypeFor[jsonschema.Schema]().Fields() {
		if field.IsExported() && holds(field.Type) && !slices.Contains(known, field.Name) {
			t.Errorf("the keyword of %s may hold schemas that are not replaced", field.Name)
		}
	}
}

// judgeOf relies on no document with a $recursiveRef being loaded. TestDynamicRef has $dynamicRef.
func TestRecursiveRefIsRefused(t *testing.T) {
	const schema = `{"$id":"urn:tree","$schema":"https://json-schema.org/draft/2019-09/schema","$recursiveAnchor":true,
		"additionalProperties":{"$recursiveRef":"#"}}`
	for _, doc := range []string{
		postSchema(schema),
		postSchema(`{"dependentSchemas":{"a":` + schema + `}}`),
		`{"x-s":` + schema + `,` + postSchema(`{"$ref":"#/x-s"}`)[1:],
	} {
		if _, problems := loadStrings(t, doc); len(problems) == 0 {
			t.Errorf("loaded %s", doc)
		}
	}
}

// A body nested to the bound is judged by its schema. One level more is refused as a whole.
func TestBodyDepthIsBounded(t *testing.T) {
	c := checkerOf(t, postSchema(`{"type":["array","object"],
		"items":{"$ref":"#/paths/~1a/post/requestBody/content/application~1json/schema"},
		"additionalProperties":{"$ref":"#/paths/~1a/post/requestBody/content/application~1json/schema"}}`))
	nested := func(open, inner, end string, levels int) string {
		return strings.Repeat(open, levels) + inner + strings.Repeat(end, levels)
	}
	tests := []struct {
		name, body string
		want       []string
	}{
		{"arrays at the bound", nested("[", "", "]", maxDepth), nil},
		{"objects at the bound", nested(`{"a":`, "{}", "}", maxDepth-1), nil},
		{"a wrong value at the bound", nested("[", "1", "]", maxDepth),
			[]string{"body " + strings.Repeat("/0", maxDepth) + " must be array or object"}},
		{"arrays over the bound", nested("[", "", "]", maxDepth+1), []string{"body  is nested too deeply"}},
		{"objects over the bound", nested(`{"a":`, "{}", "}", maxDepth), []string{"body  is nested too deeply"}},
		{"one branch over the bound", "[1,[]," + nested("[", "", "]", maxDepth) + "]", []string{"body  is nested too deeply"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/a", strings.NewReader(test.body))
			r.Header.Set("Content-Type", "application/json")
			_, err := c.request(r, nil)
			if test.want == nil {
				if err != nil {
					t.Errorf("request() = %v, want the body accepted", err)
				}
				return
			}
			wantFields(t, err, test.want...)
		})
	}
}

func TestPointerOfIsBounded(t *testing.T) {
	fill := strings.Repeat("k", maxPathLength-1)
	tests := []struct {
		name     string
		location []string
		want     string
	}{
		{"at the bound", []string{fill}, "/" + fill},
		{"one over", []string{fill + "k"}, ""},
		{"escaped tilde over", []string{fill[1:] + "~"}, ""},
		{"escaped slash over", []string{fill[1:] + "/"}, ""},
		{"cut at the enclosing value", []string{"a", fill, "b"}, "/a"},
	}
	for _, test := range tests {
		if got := pointerOf(test.location); got != test.want {
			t.Errorf("%s: %d bytes, want %d", test.name, len(got), len(test.want))
		}
	}
}

// Refused names give one failure for each object holding any, however many objects hold the same one.
func TestRefusedNamesInManyObjects(t *testing.T) {
	const objects = 1000
	c := checkerOf(t, postSchema(`{"type":"array","items":{"propertyNames":{"maxLength":1}}}`))
	tests := []struct {
		name   string
		object func(i string) map[string]any
	}{
		{"the same name", func(string) map[string]any { return map[string]any{"aa": nil} }},
		{"distinct names", func(i string) map[string]any { return map[string]any{"a" + i: nil, "b" + i: nil} }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			document := make([]any, objects)
			want := make([]string, objects)
			for i := range document {
				document[i] = test.object(strconv.Itoa(i))
				want[i] = "/" + strconv.Itoa(i)
			}

			var got []string
			for _, f := range failuresOf(c.body.content["application/json"], document) {
				got = append(got, pointerOf(f.location))
			}

			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("%d failures, want one at each of the %d objects", len(got), objects)
			}
		})
	}
}

// A refused name is reported at the objects whose schema refuses it, wherever that schema is stated,
// and at no other object that holds the name.
func TestRefusedNamesAreLocated(t *testing.T) {
	const names = `{"propertyNames":{"maxLength":1}}`
	const body = `{"free":{"aa":1},"list":[{"aa":1},{"aa":1}],"strict":{"aa":1}}`
	tests := []struct {
		name, schema string
		want         []string // the paths of the objects
	}{
		{"properties", `{"properties":{"strict":` + names + `,"free":{"type":"object"}}}`, []string{"/strict"}},
		{"pattern properties", `{"patternProperties":{"^s":` + names + `}}`, []string{"/strict"}},
		{"additional properties", `{"properties":{"free":{},"list":{}},"additionalProperties":` + names + `}`, []string{"/strict"}},
		{"unevaluated properties", `{"properties":{"free":{},"list":{}},"unevaluatedProperties":` + names + `}`, []string{"/strict"}},
		{"prefix items", `{"properties":{"list":{"prefixItems":[true,` + names + `]}}}`, []string{"/list/1"}},
		{"items", `{"properties":{"list":{"prefixItems":[true],"items":` + names + `}}}`, []string{"/list/1"}},
		{"reference", `{"$defs":{"N":` + names + `},"properties":{"strict":{"$ref":"#/paths/~1a/post/requestBody/content/application~1json/schema/$defs/N"}}}`,
			[]string{"/strict"}},
		{"dependent schema", `{"dependentSchemas":{"free":{"properties":{"strict":` + names + `}}}}`, []string{"/strict"}},
		{"condition", `{"if":` + names + `,"else":{"properties":{"strict":` + names + `}}}`, []string{"/strict"}},
		{"accepted by an alternative", `{"anyOf":[` + names + `,true]}`, nil},
		{"negated", `{"not":` + names + `}`, nil},
		{"names evaluate no property", `{"propertyNames":true,"properties":{"free":{},"list":{}},"unevaluatedProperties":` + names + `}`,
			[]string{"/strict"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/a", strings.NewReader(body))
			r.Header.Set("Content-Type", "application/json")
			_, err := checkerOf(t, postSchema(test.schema)).request(r, nil)
			if test.want == nil {
				if err != nil {
					t.Errorf("request() = %v, want the body accepted", err)
				}
				return
			}
			var want []string
			for _, path := range test.want {
				want = append(want, "body "+path+" has an invalid property name")
			}
			wantFields(t, err, want...)
		})
	}
}

func TestNumberWithinTheBounds(t *testing.T) {
	c := checkerOf(t, postSchema(`{"type":"array","items":{"type":"integer","minimum":1}}`))
	body := "[12345678901234567890,1" + strings.Repeat("0", maxNumberLength-1) + "]"
	r := httptest.NewRequest(http.MethodPost, "/a", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if _, err := c.request(r, nil); err != nil {
		t.Errorf("error = %v, want none", err)
	}
}

func TestRequestBody(t *testing.T) {
	doc := apiDocument(`{"/a":{"post":{"parameters":[{"name":"q","in":"query","required":true,"schema":{}}],"requestBody":{"required":true,"content":{
		"Application/JSON; charset=utf-8":{"schema":{"type":"integer"}},
		"application/*":{},"text/plain":{}}}}}}`)
	c := checkerOf(t, doc)
	optional := checkerOf(t, postSchema(`{}`))
	none := checkerOf(t, apiDocument(`{"/a":{"post":{}}}`))
	anything := checkerOf(t, apiDocument(`{"/a":{"post":{"requestBody":{"content":{"*/*":{"schema":{"type":"integer"}}}}}}}`))
	taking := func(content string) *checker {
		return checkerOf(t, `{"openapi":"3.1.0","info":{"title":"t","version":"1"},
			"paths":{"/a":{"post":{"requestBody":{"content":{`+content+`}},`+noContent+`}}},
			"components":{"schemas":{
				"File":{"description":"d","$ref":"#/components/schemas/Bytes"},
				"Bytes":{"type":"string","format":"binary","contentMediaType":"image/png","x-a":1},
				"Short":{"$ref":"#/components/schemas/Text"},"Text":{"type":"string","maxLength":1}}}}`)
	}
	const binary = `{"schema":{"type":"string","format":"binary"}}`

	tests := []struct {
		name        string
		c           *checker
		contentType string
		body        string
		chunked     bool
		limit       int64
		status      int    // 0 when the request passes
		read        string // the JSON body handed on
		unread      string // what r.Body still holds
	}{
		{name: "json", c: c, contentType: "application/json; charset=x", body: "1", read: "1", unread: "1"},
		{name: "json of unknown length", c: c, contentType: "application/json", body: "12", chunked: true, read: "12", unread: "12"},
		{name: "+json matched by a range", c: c, contentType: "application/x+json", body: `"s"`, read: `"s"`, unread: `"s"`},
		{name: "not json", c: c, contentType: "text/plain", body: "hello", chunked: true, unread: "hello"},
		{name: "any type, json", c: anything, contentType: "application/json", body: `"s"`, status: 400},
		{name: "any type", c: anything, contentType: "image/png", body: "x", status: 415},
		{name: "any type, sent as the range", c: anything, contentType: "*/*", body: "x", status: 415},
		{name: "any type, binary", c: taking(`"*/*":` + binary), contentType: "image/png", body: "x", unread: "x"},
		{name: "range, binary", c: taking(`"image/*":` + binary), contentType: "image/png", body: "x", unread: "x"},
		{name: "range, binary through $ref", c: taking(`"image/*":{"schema":{"$ref":"#/components/schemas/File"}}`), contentType: "image/png", body: "x", unread: "x"},
		{name: "range, rule through $ref", c: taking(`"image/*":{"schema":{"$ref":"#/components/schemas/Short"}}`), contentType: "image/png", body: "x", status: 415},
		{name: "range, rule beside $ref", c: taking(`"image/*":{"schema":{"$ref":"#/components/schemas/File","minLength":2}}`), contentType: "image/png", body: "x", status: 415},
		{name: "range, unknown keyword", c: taking(`"Image/*; a=b":{"schema":{"contentSchema":{}}}`), contentType: "image/png", body: "x", status: 415},
		{name: "range, other format", c: taking(`"text/*":{"schema":{"type":"string","format":"email"}}`), contentType: "text/plain", body: "x", status: 415},
		{name: "range, true", c: taking(`"image/*":{"schema":true}`), contentType: "image/png", body: "x", unread: "x"},
		{name: "range, false", c: taking(`"image/*":{"schema":false}`), contentType: "image/png", body: "x", status: 415},
		{name: "range, no schema", c: taking(`"image/*":{}`), contentType: "image/png", body: "x", unread: "x"},
		{name: "exact form with a schema", c: taking(`"multipart/form-data":{"schema":{"type":"object","required":["f"]}},"*/*":{"schema":false}`), contentType: "multipart/form-data; boundary=b", body: "x", unread: "x"},
		{name: "absent and optional", c: optional},
		{name: "absent, unknown length", c: optional, chunked: true},
		{name: "absent, no body declared", c: none, contentType: "text/plain"},
		{name: "undeclared type", c: c, contentType: "image/png", body: "x", status: 415},
		{name: "no type", c: c, body: "1", status: 415},
		{name: "no body declared", c: none, contentType: "application/json", body: "1", chunked: true, status: 415},
		{name: "415 before 413", c: c, body: "123456", limit: 2, status: 415},
		{name: "too large", c: c, contentType: "application/json", body: "123456", limit: 2, status: 413},
		{name: "too large, unknown length", c: c, contentType: "application/json", body: "1", chunked: true, limit: -1, status: 413},
		{name: "malformed", c: c, contentType: "application/json", body: "{", status: 400},
		{name: "trailing data", c: c, contentType: "application/json", body: "1 2", status: 400},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			target := "/a"
			if test.c == c {
				target += "?q=1"
			}
			r := httptest.NewRequest(http.MethodPost, target, strings.NewReader(test.body))
			if test.chunked {
				r.ContentLength = -1
			}
			if test.contentType != "" {
				r.Header.Set("Content-Type", test.contentType)
			}
			if test.limit != 0 {
				r.Body = http.MaxBytesReader(httptest.NewRecorder(), r.Body, max(test.limit, 0))
			}
			got, err := test.c.request(r, nil)
			if test.status != 0 {
				var rejection *httpserver.Rejection
				if !errors.As(err, &rejection) || rejection.Status != test.status {
					t.Fatalf("error = %v, want status %d", err, test.status)
				}
				return
			}
			if err != nil {
				t.Fatalf("request() = %v", err)
			}
			left, _ := io.ReadAll(r.Body)
			if string(got.body) != test.read || string(left) != test.unread {
				t.Errorf("body = %q, left %q, want %q and %q", got.body, left, test.read, test.unread)
			}
		})
	}

	// A missing required body is listed beside the parameter errors.
	_, err := c.request(httptest.NewRequest(http.MethodPost, "/a", nil), nil)
	wantFields(t, err, "query q is required", "body  is required")

	// A request that is not read from a connection can have no body to read at all.
	bare, err := http.NewRequest(http.MethodPost, "/a", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := optional.request(bare, nil); err != nil {
		t.Errorf("request() without a body = %v", err)
	}
}

// The Host header of a request is r.Host, which is what a declared Host parameter reads.
func TestHostHeaderParameter(t *testing.T) {
	for _, name := range []string{"Host", "host"} {
		t.Run(name, func(t *testing.T) {
			c := checkerOf(t, `{"openapi":"3.1.0","info":{"title":"t","version":"1"},"paths":{"/a":{"get":{
				"parameters":[{"name":"`+name+`","in":"header","required":true,"schema":{"type":"string","maxLength":12}}],
				"responses":{"204":{"description":"none"}}}}}}`)
			r := httptest.NewRequest(http.MethodGet, "/a", nil)
			r.Host = "example.com"
			result, err := c.request(r, nil)
			if err != nil || result.header[name] != "example.com" {
				t.Fatalf("request = %v, %v, want the host", result, err)
			}
			r.Host = "other.example.com"
			_, err = c.request(r, nil)
			wantFields(t, err, "header "+name+" must have at most 12 characters")
		})
	}
}

// Two members of one name leave open which of them a handler reads, whatever way it reads the body.
func TestRequestBodyRepeatingANameIsRefused(t *testing.T) {
	doc := apiDocument(`{"/a":{"post":{"requestBody":{"content":{"application/json":{},"application/x+json":{},"text/plain":{}}},` + noContent + `}}}`)
	type body struct{ User struct{ Name, Role string } }
	calls := 0
	handlers := map[string]Operation{
		"typed": POST("/a", func(context.Context, *Request[body]) (*Response[NoBody], error) {
			calls++
			return &Response[NoBody]{Status: http.StatusNoContent}, nil
		}),
		"raw": Raw("POST", "/a", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls++
			w.WriteHeader(http.StatusNoContent)
		})),
	}
	for name, operation := range handlers {
		h, _ := serverOf(t, apiOf(doc).Handle(operation), nil)
		for _, sent := range []string{
			`{"user":{"role":"admin"},"user":{"name":"x"}}`,
			`{"list":[{"a":1,"a":1}]}`,
			`{"a":1,"\u0061":2}`,
			"{\"\xff\":1,\"\xfe\":2}",
		} {
			for _, contentType := range []string{"application/json", "application/x+json"} {
				calls = 0
				w := send(h, "POST", "/a", false, strings.NewReader(sent), "Content-Type", contentType)
				if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "request body is not valid JSON") || calls != 0 {
					t.Errorf("%s: %s %q = %d %s, %d calls; want it refused as invalid JSON", name, contentType, sent, w.Code, w.Body, calls)
				}
			}
		}
		calls = 0
		for _, sent := range []string{`{"a":{"a":1},"A":[{"a":1},{"a":1}]}`, "{\"a\":\"\xff\"}"} {
			if w := send(h, "POST", "/a", false, strings.NewReader(sent), "Content-Type", "application/json"); w.Code != http.StatusNoContent {
				t.Errorf("%s: %q = %d %s, want it served", name, sent, w.Code, w.Body)
			}
		}
	}
	h, _ := serverOf(t, apiOf(doc).Handle(handlers["raw"]), nil)
	if w := send(h, "POST", "/a", false, strings.NewReader(`{"a":1,"a":2}`), "Content-Type", "text/plain"); w.Code != http.StatusNoContent {
		t.Errorf("text that looks like JSON = %d, want it served", w.Code)
	}
}

func TestResponse(t *testing.T) {
	doc := apiDocument(`{"/a":{"get":{"responses":{
		"200":{"description":"d","content":{"application/json":{"schema":{"type":"object","required":["n"],"additionalProperties":false,"properties":{"n":{"type":"integer"},"m":{"type":"integer","minimum":0}}}},"text/plain":{}}},
		"201":{"description":"d","content":{"application/problem+json":{}}},
		"204":{"description":"d"},
		"304":{"description":"d","content":{"application/json":{}}},
		"410":{"description":"d"},
		"5XX":{"description":"d","content":{"text/plain":{}}}}}}}`)
	c := checkerOf(t, doc)
	fallback := checkerOf(t, apiDocument(`{"/a":{"get":{"responses":{"default":{"description":"d","content":{"text/plain":{}}}}}}}`))

	bare := checkerOf(t, apiDocument(`{"/a":{"get":{`+noContent+`}}}`))

	const schema = "/paths/~1a/get/responses/200/content/application~1json/schema"
	tests := []struct {
		name        string
		c           *checker
		method      string
		status      int // 0 writes no status
		contentType string
		body        string
		refused     string // the error, empty when the response is sent
		sent        string // the body that reaches the client
		length      string
	}{
		{name: "json", c: c, contentType: "application/json", body: `{"n":1}`, sent: `{"n":1}`, length: "7"},
		{name: "head", c: c, method: http.MethodHead, contentType: "application/json", body: `{"n":1}`, length: "7"},
		{name: "streamed", c: c, contentType: "text/plain; charset=utf-8", body: "s3cret", sent: "s3cret"},
		{name: "streamed head", c: c, method: http.MethodHead, contentType: "text/plain", body: "s3cret"},
		{name: "wrong value", c: c, contentType: "application/json", body: `{"n":"s3cret"}`, refused: "type at " + schema + "/properties/n"},
		{name: "huge number of a type", c: c, contentType: "application/json", body: `{"n":1e1000000000}`, refused: "number"},
		{name: "huge number under a minimum", c: c, contentType: "application/json", body: `{"n":1,"m":1e999999}`, refused: "number"},
		{name: "long number", c: c, contentType: "application/json", body: `{"n":1` + strings.Repeat("0", maxNumberLength) + `}`, refused: "number"},
		{name: "missing property", c: c, contentType: "application/json", body: `{}`, refused: "required at " + schema},
		{name: "undeclared property", c: c, contentType: "application/json", body: `{"n":1,"s3cret":1}`, refused: "additionalProperties at " + schema},
		{name: "a repeated name", c: c, contentType: "application/json", body: `{"n":"s3cret","n":1}`, refused: "json"},
		{name: "not json", c: c, contentType: "application/json", body: `s3cret`, refused: "json"},
		{name: "no body", c: c, contentType: "application/json", refused: "json"},
		{name: "nothing written", c: c, refused: "content type"},
		{name: "no content type", c: c, body: `{"n":1}`, refused: "content type"},
		{name: "undeclared content type", c: c, contentType: "text/html", body: "s3cret", refused: "content type"},
		{name: "json without a schema", c: c, status: 201, contentType: "application/problem+json", body: `[]`, sent: `[]`, length: "2"},
		{name: "no content", c: c, status: 204},
		{name: "a body where none is declared", c: c, status: 204, body: "s3cret", refused: "body"},
		{name: "not modified", c: c, status: 304},
		{name: "a body where HTTP allows none", c: c, status: 304, contentType: "application/json", body: "1", refused: "body"},
		{name: "range", c: c, status: 503, contentType: "text/plain", body: "down", sent: "down"},
		{name: "undeclared success", c: c, status: 202, contentType: "application/problem+json", refused: "status"},
		{name: "undeclared redirect", c: c, status: 302, refused: "status"},
		{name: "undeclared problem", c: c, status: 404, contentType: "application/problem+json", body: "{}", sent: "{}"},
		{name: "undeclared problem, lowest status", c: c, status: 400, contentType: "application/problem+json", body: "{}", sent: "{}"},
		{name: "undeclared problem, highest status", c: bare, status: 599, contentType: "application/problem+json", body: "{}", sent: "{}"},
		{name: "problem of an error without content", c: c, status: 410, contentType: "application/problem+json", body: "{}", sent: "{}"},
		{name: "other body of an error without content", c: c, status: 410, contentType: "text/plain", body: "s3cret", refused: "body"},
		{name: "error without content", c: c, status: 410},
		{name: "problem of a success without content", c: c, status: 204, contentType: "application/problem+json", body: "{}", refused: "body"},
		{name: "undeclared error", c: c, status: 404, contentType: "text/plain", body: "s3cret", refused: "status"},
		{name: "undeclared error without content type", c: c, status: 404, refused: "status"},
		{name: "default", c: fallback, status: 418, contentType: "text/plain", body: "tea", sent: "tea"},
		{name: "default refuses problem", c: fallback, status: 404, contentType: "application/problem+json", refused: "content type"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			method := test.method
			if method == "" {
				method = http.MethodGet
			}
			recorder := httptest.NewRecorder()
			recorder.Header().Set("X-Outer", "kept")
			w := test.c.response(recorder, httptest.NewRequest(method, "/a", nil))
			w.Header().Set("X-Secret", "s3cret")
			if test.contentType != "" {
				w.Header().Set("Content-Type", test.contentType)
			}
			if test.status != 0 {
				w.WriteHeader(test.status)
			}
			if test.body != "" {
				if n, err := w.Write([]byte(test.body)); n != len(test.body) || err != nil {
					t.Errorf("Write() = %d, %v", n, err)
				}
			}
			err := w.finish()

			if test.refused != "" {
				if err == nil || err.Error() != "openapi: response refused: "+test.refused {
					t.Errorf("finish() = %v, want %s", err, test.refused)
				}
				if recorder.Body.Len() > 0 || len(recorder.Header()) != 1 || recorder.Flushed {
					t.Errorf("sent %q with %v, want nothing", recorder.Body, recorder.Header())
				}
				return
			}
			if err != nil {
				t.Fatalf("finish() = %v", err)
			}
			status := test.status
			if status == 0 {
				status = http.StatusOK
			}
			if recorder.Code != status || recorder.Body.String() != test.sent {
				t.Errorf("sent %d %q, want %d %q", recorder.Code, recorder.Body, status, test.sent)
			}
			header := recorder.Result().Header
			if header.Get("X-Secret") != "s3cret" || header.Get("X-Outer") != "kept" || header.Get("Content-Length") != test.length {
				t.Errorf("header = %v, want Content-Length %q", header, test.length)
			}
		})
	}
}

// A response to HEAD has no body, so a declared HEAD operation need not write the one its content
// describes. A body it does write is checked, as are its status and Content-Type.
func TestDeclaredHeadNeedsNoBody(t *testing.T) {
	doc := apiDocument(`{"/a":{"head":{` + integerAnswer + `}}}`)
	header := http.Header{"Content-Type": {"application/json"}, "Content-Length": {"7"}}
	typed := func(res Response[NoBody]) Operation {
		return Typed("HEAD", "/a", func(context.Context, *Request[NoBody]) (*Response[NoBody], error) { return &res, nil })
	}
	raw := func(body string) Operation {
		return Raw("HEAD", "/a", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			maps.Copy(w.Header(), header)
			_, _ = io.WriteString(w, body)
		}))
	}
	tests := []struct {
		name      string
		operation Operation
		status    int
	}{
		{"typed", typed(Response[NoBody]{Header: header}), http.StatusOK},
		{"raw", raw(""), http.StatusOK},
		{"raw with a body the schema allows", raw(`{"n":1}`), http.StatusOK},
		{"raw with a body the schema refuses", raw(`{"n":"s"}`), http.StatusInternalServerError},
		{"no content type", typed(Response[NoBody]{}), http.StatusInternalServerError},
		{"undeclared status", typed(Response[NoBody]{Status: http.StatusAccepted, Header: header}), http.StatusInternalServerError},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			h, _ := serverOf(t, apiOf(doc).Handle(test.operation), nil)
			w := send(h, http.MethodHead, "/a", false, nil)
			if w.Code != test.status {
				t.Fatalf("answer = %d %v %s, want %d", w.Code, w.Header(), w.Body, test.status)
			}
			if w.Code == http.StatusOK && (w.Body.Len() != 0 || w.Header().Get("Content-Type") != "application/json" ||
				w.Header().Get("Content-Length") != "7") {
				t.Errorf("answer = %v %q, want the headers of the handler and no body", w.Header(), w.Body)
			}
		})
	}
}

// A property name of a body is data, so a refusal names where the document states the rule.
func TestRefusalHoldsNoPropertyName(t *testing.T) {
	const schema = "/paths/~1a/get/responses/200/content/application~1json/schema"
	tests := []struct {
		name, schema, body, want string
	}{
		{"pattern property", `{"patternProperties":{"@":{"type":"integer"}}}`, `{"alice@example.com":null}`,
			"type at " + schema + "/patternProperties/@"},
		{"declared names that are escaped", `{"additionalProperties":{"properties":{"a b%#/":{"type":"integer"}}}}`,
			`{"alice@example.com":{"a b%#/":null}}`, "type at " + schema + "/additionalProperties/properties/a b%#~1"},
		{"refused names", `{"allOf":[{"propertyNames":{"maxLength":1}},{"propertyNames":{"maxLength":2}}]}`,
			`{"alice@example.com":1}`, "propertyNames at " + schema + "/allOf/0/propertyNames"},
		{"huge number", `{"additionalProperties":{"type":"integer"}}`, `{"alice@example.com":1e999999}`, "number"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c := checkerOf(t, apiDocument(`{"/a":{"get":{"responses":{"200":{"description":"d","content":{"application/json":{"schema":`+
				test.schema+`}}}}}}}`))
			w := c.response(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/a", nil))
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(test.body))
			if err := w.finish(); err == nil || err.Error() != "openapi: response refused: "+test.want {
				t.Errorf("finish() = %v, want %s", err, test.want)
			}
		})
	}
}

func TestResponseStreamsAndFlushes(t *testing.T) {
	c := checkerOf(t, apiDocument(`{"/a":{"get":{"responses":{"200":{"description":"d","content":{"text/event-stream":{},"application/json":{}}}}}}}`))
	for contentType, streams := range map[string]bool{"text/event-stream": true, "application/json": false} {
		recorder := httptest.NewRecorder()
		w := c.response(recorder, httptest.NewRequest(http.MethodGet, "/a", nil))
		w.Header().Set("Content-Type", contentType)
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Fatalf("Flush() = %v", err)
		}
		_, _ = w.Write([]byte("1"))
		if recorder.Flushed != streams || (recorder.Body.Len() > 0) != streams {
			t.Errorf("%s: flushed %t, sent %q before the handler returned", contentType, recorder.Flushed, recorder.Body)
		}
	}
}

func TestRawHandlerSetsItsDeadlines(t *testing.T) {
	var read, write error
	h, _ := serverOf(t, apiOf(apiDocument(`{"/a":{"get":{`+noContent+`}}}`)).Handle(Raw("GET", "/a",
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			controller := http.NewResponseController(w)
			read, write = controller.SetReadDeadline(time.Time{}), controller.SetWriteDeadline(time.Time{})
			w.WriteHeader(http.StatusNoContent)
		}))), nil)
	// Only the writer of a real connection has deadlines.
	server := httptest.NewServer(h)
	defer server.Close()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/a", nil)
	if err != nil {
		t.Fatal(err)
	}
	answer, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = answer.Body.Close()
	if answer.StatusCode != http.StatusNoContent || read != nil || write != nil {
		t.Errorf("answer = %d, SetReadDeadline = %v, SetWriteDeadline = %v", answer.StatusCode, read, write)
	}
}

// The values of trailers are set once the body is written, and only a real server sends them.
func TestResponseSendsItsTrailers(t *testing.T) {
	const doc = `{"/a":{"get":{"responses":{"200":{"description":"d","content":{"application/octet-stream":{},"application/json":{}}}}}}}`
	for _, contentType := range []string{"application/octet-stream", "application/json"} {
		t.Run(contentType, func(t *testing.T) {
			h, _ := serverOf(t, apiOf(apiDocument(doc)).Handle(Raw("GET", "/a", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", contentType)
				w.Header().Add("Trailer", "x-checksum, X-Size")
				w.Header().Add("Trailer", "X-Signature")
				if contentType == "application/json" {
					w.Header().Set("Content-Length", "4")
				}
				_, _ = w.Write([]byte("1234"))
				w.Header().Set("X-Checksum", "c")
				w.Header().Set("X-Size", "4")
				w.Header().Set("X-Signature", "s")
				w.Header().Set(http.TrailerPrefix+"X-Late", "l")
				w.Header().Set("X-Unannounced", "u")
			}))), nil)
			server := httptest.NewServer(h)
			defer server.Close()
			request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/a", nil)
			if err != nil {
				t.Fatal(err)
			}
			answer, err := server.Client().Do(request)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = answer.Body.Close() }()
			// The trailers are known once the body is read to its end.
			body, err := io.ReadAll(answer.Body)
			if err != nil || string(body) != "1234" {
				t.Fatalf("body = %q, %v", body, err)
			}
			want := http.Header{"X-Checksum": {"c"}, "X-Size": {"4"}, "X-Signature": {"s"}, "X-Late": {"l"}}
			if !reflect.DeepEqual(answer.Trailer, want) || answer.Header.Get("X-Unannounced") != "" {
				t.Errorf("trailer = %v, header = %v, want trailer %v", answer.Trailer, answer.Header, want)
			}
		})
	}
}

// A handler that streams until a flush fails would otherwise go on with nothing sent and nothing logged.
func TestFlushReportsARefusedResponse(t *testing.T) {
	doc := apiDocument(`{"/a":{"get":{"responses":{"200":{"description":"d","content":{"text/plain":{}}}}}}}`)
	var flushed error
	h, logs := serverOf(t, apiOf(doc).Handle(Raw("GET", "/a", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "s3cret")
		flushed = http.NewResponseController(w).Flush()
	}))), nil)
	wantProblem(t, send(h, "GET", "/a", false, nil), http.StatusInternalServerError, httpserver.CodeInternal)
	wantErrors(t, logs, 1)
	if flushed == nil || flushed.Error() != "openapi: response refused: content type" {
		t.Errorf("Flush() = %v, want the refusal", flushed)
	}
}

// The outer writer refuses an invalid status with nothing sent, so a middleware inside the operation can still
// answer, without the headers of the handler.
func TestResponseCanBeAnsweredAfterAnInvalidStatus(t *testing.T) {
	doc := apiDocument(`{"/a":{"get":{"responses":{"default":{"description":"d","content":{"text/plain":{}}}}}}}`)
	h, _ := serverOf(t, apiOf(doc).Handle(Raw("GET", "/a", httpserver.Recover(logging.Discard())(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("Set-Cookie", "a=b")
		w.WriteHeader(1000)
	})))), nil)
	answer := send(h, "GET", "/a", false, nil)
	wantProblem(t, answer, http.StatusInternalServerError, httpserver.CodeInternal)
	if got := answer.Header().Get("Set-Cookie"); got != "" {
		t.Errorf("Set-Cookie = %q, want none", got)
	}
}

// A streamed response has begun though the writer below cannot flush, so a middleware inside the operation
// answers nothing more, while the handler still sees that flushing is unsupported.
func TestResponseBeginsWithAnUnsupportedFlush(t *testing.T) {
	doc := apiDocument(`{"/a":{"get":{"responses":{"200":{"description":"d","content":{"text/event-stream":{}}}}}}}`)
	flush := func(w http.ResponseWriter) error {
		w.Header().Set("Content-Type", "text/event-stream")
		err := http.NewResponseController(w).Flush()
		if !errors.Is(err, http.ErrNotSupported) {
			t.Errorf("Flush() = %v, want http.ErrNotSupported", err)
		}
		return err
	}
	logs := logtest.New()
	for name, test := range map[string]struct {
		handler http.Handler
		body    string
		aborts  any
	}{
		"Handler": {handler: httpserver.Handler(func(w http.ResponseWriter, _ *http.Request) error { return flush(w) })},
		"Recover": {
			handler: httpserver.Recover(logging.Discard())(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { panic(flush(w)) })),
			aborts:  http.ErrAbortHandler,
		},
		"RequireAuth": {handler: httpserver.RequireAuth(flushingResponder(flush))(http.NotFoundHandler())},
		"Log": {handler: httpserver.Log(logging.Wrap(logs, logging.HandlerOptions{}))(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_ = flush(w)
			w.WriteHeader(http.StatusInternalServerError)
		}))},
		"a handler that goes on": {
			handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				for _, event := range []string{"1", "2", "3"} {
					_, _ = io.WriteString(w, event)
					if err := flush(w); err != nil && !errors.Is(err, http.ErrNotSupported) {
						return
					}
				}
			}),
			body: "123",
		},
	} {
		t.Run(name, func(t *testing.T) {
			h, _ := serverOf(t, apiOf(doc).Handle(Raw("GET", "/a", test.handler)), nil)
			defer func() {
				if v := recover(); v != test.aborts {
					t.Errorf("panic = %v, want %v", v, test.aborts)
				}
			}()
			// The writer http.TimeoutHandler passes on supports no flush.
			answer := send(http.TimeoutHandler(h, time.Minute, ""), "GET", "/a", false, nil)
			if answer.Code != http.StatusOK || answer.Body.String() != test.body {
				t.Errorf("answer = %d %q, want 200 with %q", answer.Code, answer.Body, test.body)
			}
		})
	}
	logs.RequireRecord(t, slog.LevelInfo, "http request", map[string]any{"status": int64(http.StatusOK)})
}

// flushingResponder refuses every request, flushes and leaves the answer to the middleware.
type flushingResponder func(http.ResponseWriter) error

func (flushingResponder) Authenticate(*http.Request) (securityctx.Principal, error) {
	return nil, errors.New("no credentials")
}

func (flushingResponder) Challenge() string { return "Bearer" }

func (f flushingResponder) RespondUnauthenticated(w http.ResponseWriter, _ *http.Request, _ error) bool {
	_ = f(w)
	return false
}

// An informational response carries the handler's headers and leaves them out of the final one.
func TestResponseInformational(t *testing.T) {
	c := checkerOf(t, apiDocument(`{"/a":{"get":{"responses":{"204":{"description":"d"}}}}}`))
	outer := &statusRecorder{header: http.Header{}}
	w := c.response(outer, httptest.NewRequest(http.MethodGet, "/a", nil))
	w.Header().Set("Link", "</s.css>")
	w.WriteHeader(http.StatusContinue)
	w.WriteHeader(http.StatusEarlyHints)
	w.WriteHeader(http.StatusOK)
	if err := w.finish(); err == nil {
		t.Fatal("finish() = nil, want the undeclared status refused")
	}
	if !slices.Equal(outer.sent, []string{"100 </s.css>", "103 </s.css>"}) || len(outer.header) != 0 {
		t.Errorf("sent %q and left %v", outer.sent, outer.header)
	}
}

type statusRecorder struct {
	header http.Header
	sent   []string
}

func (s *statusRecorder) Header() http.Header         { return s.header }
func (s *statusRecorder) Write(b []byte) (int, error) { return len(b), nil }
func (s *statusRecorder) WriteHeader(status int) {
	s.sent = append(s.sent, strconv.Itoa(status)+" "+s.header.Get("Link"))
}
