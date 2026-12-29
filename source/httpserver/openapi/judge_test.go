package openapi

import (
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

const nestedSelf = `{"$ref":"#` + nestedSchema + `"}`

// branching are recursive schemas that lead to the member "child" through two branches.
func branching() map[string]string {
	return map[string]string{
		"anyOf": `{"type":"object","anyOf":[{"required":["a"],"properties":{"child":` + nestedSelf + `}},
		{"required":["b"],"properties":{"child":` + nestedSelf + `}}]}`,
		"oneOf": `{"type":"object","oneOf":[{"properties":{"child":` + nestedSelf + `,"op":{"const":"and"}}},
		{"properties":{"child":` + nestedSelf + `,"op":{"const":"or"}}}]}`,
		"allOf": `{"type":"object","allOf":[{"properties":{"child":` + nestedSelf + `}},{"properties":{"child":` + nestedSelf + `}}]}`,
		"not": `{"type":"object","not":{"anyOf":[{"properties":{"child":{"not":` + nestedSelf + `}},"required":["child"]},
		{"properties":{"child":{"not":` + nestedSelf + `}},"required":["child"]}]}}`,
		"items":    `{"type":"array","allOf":[{"items":` + nestedSelf + `},{"items":` + nestedSelf + `}]}`,
		"contains": `{"type":"object","properties":{"child":{"allOf":[{"contains":` + nestedSelf + `},{"contains":` + nestedSelf + `}]}}}`,
	}
}

// Judging a member anew for each branch that leads to it doubles the work at every level, and this test
// then does not end.
func TestBranchesThatLeadToOneMember(t *testing.T) {
	const levels = 2000
	tests := []struct {
		schema, open, valid, end string
		wrong                    string // in place of valid
		want                     string // the one failure with wrong, by the depth of the value and message
	}{
		{"anyOf", `{"a":1,"b":1,"child":`, `{"a":1}`, `}`, `5`, "0 must match an allowed schema"},
		{"oneOf", `{"op":"or","child":`, `{"op":"or"}`, `}`, `{"op":"xor"}`, "0 must match exactly one allowed schema"},
		{"allOf", `{"child":`, `{}`, `}`, `5`, strconv.Itoa(levels) + " must be object"},
		{"not", `{"child":`, `{}`, `}`, `5`, "0 is invalid"},
		{"items", `[`, `[]`, `]`, `5`, strconv.Itoa(levels) + " must be array"},
		{"contains", `{"child":[`, `{}`, `]}`, `5`, "1 is invalid"},
	}
	for _, test := range tests {
		t.Run(test.schema, func(t *testing.T) {
			schema := checkerOf(t, postSchema(branching()[test.schema])).body.content["application/json"]
			for _, leaf := range []string{test.valid, test.wrong} {
				document, err := decodeJSON([]byte(strings.Repeat(test.open, levels) + leaf + strings.Repeat(test.end, levels)))
				if err != nil {
					t.Fatal(err)
				}
				got := map[string]bool{}
				for _, f := range failuresOf(schema, document) {
					got[strconv.Itoa(len(f.location))+" "+f.text()] = true
				}
				if leaf == test.valid {
					if len(got) > 0 {
						t.Errorf("failures of a valid value = %v", got)
					}
					continue
				}
				if len(got) != 1 || !got[test.want] {
					t.Errorf("failures = %v, want %q", got, test.want)
				}
			}
		})
	}
}

// What is under a "not" is judged once for each member while the failures beside it are listed too.
func TestBranchesUnderNotBesideAFailure(t *testing.T) {
	const levels = 2000
	schema := checkerOf(t, postSchema(`{"dependentRequired":{"a":["b"]},`+branching()["not"][1:])).body.content["application/json"]
	document, err := decodeJSON([]byte(`{"a":1,"child":` + nest("child", "{}", levels) + `}`))
	if err != nil {
		t.Fatal(err)
	}
	got := failuresOf(schema, document)
	if len(got) != 1 || len(got[0].location) != 0 || got[0].text() != `is missing the property "b"` {
		t.Errorf("failures = %v, want the missing property alone", got)
	}
}

// A member that was listed keeps its verdict for the next schema that leads to it.
func TestListedMemberKeepsItsVerdict(t *testing.T) {
	const closed = `{"properties":{"p":{"$ref":"#` + nestedSchema + `/$defs/P","unevaluatedProperties":false}}}`
	c := checkerOf(t, postSchema(`{"$defs":{"P":{"properties":{"v":{"type":"object"}}}},"required":["r"],"allOf":[`+closed+`,`+closed+`]}`))
	wantFields(t, post(c, `{"p":{"v":{"a":1}}}`), `body  is missing the property "r"`)
}

func TestMemory(t *testing.T) {
	const start = 1 << 20
	schema, other := &jsonschema.Schema{}, &jsonschema.Schema{}
	m := memory{}
	for i := range uintptr(64) {
		m.remember(schema, start+16*i, i%3 == 0)
	}
	if len(m) != 1 {
		t.Errorf("the verdicts on 1024 bytes of values take %d entries, want 1", len(m))
	}
	for i := range uintptr(64) {
		if accepted, judged := m.recall(schema, start+16*i); !judged || accepted != (i%3 == 0) {
			t.Errorf("value %d: accepted %t, judged %t", i, accepted, judged)
		}
	}
	for name, at := range map[string]struct {
		schema *jsonschema.Schema
		id     uintptr
	}{"another schema": {other, start}, "the value before": {schema, start - 16}, "the value after": {schema, start + 1024}} {
		if _, judged := m.recall(at.schema, at.id); judged {
			t.Errorf("%s has a verdict", name)
		}
	}
}

func TestUniqueItems(t *testing.T) {
	c := checkerOf(t, postSchema(`{"items":`+nestedSelf+`,"additionalProperties":`+nestedSelf+`,"uniqueItems":true}`))
	const refused = " must not have duplicate items"
	tests := []struct {
		name, body string
		want       []string
	}{
		{"types", `[0,"0",false,"false",null,"null",[],{},"",[[]],[{}],"number0"]`, nil},
		{"signs", `[[1,2],[1,-2],[-1,2],[-1,-2]]`, nil},
		{"boundaries", `[["a","b"],["ab"],["","ab"],["ab",""],[["a"],"b"],["a",["b"]],["string","a"]]`, nil},
		{"names and values", `[{"a":"b"},{"b":"a"},{"a":"b","c":"d"},{"a":"c","b":"d"},["a","b"]]`, nil},
		{"one name or one value", `[{"a":1},{"a":2},{"b":1}]`, nil},
		{"powers", `[1,10,100,0.1,0.01,1e999,1e-999,1.01,101]`, nil},
		{"numbers", `[1,1.0]`, []string{"body " + refused}},
		{"exponents", `[10e-1,0.1E+1]`, []string{"body " + refused}},
		{"zeros", `[0,-0.00e5]`, []string{"body " + refused}},
		{"strings", `["\u0061","a"]`, []string{"body " + refused}},
		{"empty", `[[[]],[[]]]`, []string{"body " + refused}},
		{"member orders", `[{"a":1,"b":[2,{}]},{"b":[2.0,{}],"a":1e0}]`, []string{"body " + refused}},
		{"nested", `[[1,1],{"a":[[2],[20e-1]]}]`, []string{"body /0" + refused}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := post(c, test.body)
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

// Arrays that differ only in signs, or in where one string ends and the next begins, share no digest.
func TestDigestsAreDistinct(t *testing.T) {
	var arrays []any // all held until the end, since a judge knows an array by its address
	for i := range 1 << 10 {
		signs := make([]any, 10)
		for bit := range signs {
			signs[bit] = json.Number([]string{"1", "-1"}[i>>bit&1])
		}
		arrays = append(arrays, signs)
	}
	const tag = "\x04"
	for i := range 40 {
		for k := i; k < 40; k++ {
			arrays = append(arrays, []any{strings.Repeat(tag, i), strings.Repeat(tag, k-i), strings.Repeat(tag, 40-k)})
		}
	}

	j := (&judges{}).get()
	seen := map[digest]any{}
	for _, array := range arrays {
		d := j.digest(array)
		if other, found := seen[d]; found {
			t.Fatalf("%q and %q have one digest", other, array)
		}
		seen[d] = array
	}
}

// The digest of an array or object begins with its type, so that neither is that of a text or of the other.
func TestDigestBeginsWithTheType(t *testing.T) {
	a, one := sha256.Sum256([]byte("stringa")), sha256.Sum256([]byte("number1e0"))
	held := string(a[:]) + string(one[:])
	j := (&judges{}).get()
	for kind, value := range map[string]any{
		"array":  []any{"a", json.Number("1")},
		"object": map[string]any{"a": json.Number("1")},
	} {
		if j.digest(value) != sha256.Sum256([]byte(kind+held)) {
			t.Errorf("the digest of %v is not that of %q and the digests it holds", value, kind)
		}
	}
}

func TestPlainNumber(t *testing.T) {
	for text, want := range map[string]string{
		"0": "0", "-0.00e5": "0", "1": "1e0", "1.0": "1e0", "-1200": "-12e2", "0.012": "12e-3", "1.50E+3": "15e2", "10e-1": "1e0",
	} {
		if got := plainNumber(text); got != want {
			t.Errorf("plainNumber(%q) = %q, want %q", text, got, want)
		}
	}
}

// Bodies of one shape checked one after another reuse a judge and memory at the same addresses, and
// concurrent ones share the compiled schema. Each has its own verdict.
func TestVerdictsStayWithTheirBody(t *testing.T) {
	c := checkerOf(t, postSchema(branching()["anyOf"]))
	const open = `{"a":1,"b":1,"child":`
	var group sync.WaitGroup
	for worker := range 8 {
		group.Go(func() {
			for i := range 200 {
				leaf, valid := `{"a":1}`, (worker+i)%2 == 0
				if !valid {
					leaf = `{"c":1}`
				}
				if err := post(c, strings.Repeat(open, 5)+leaf+strings.Repeat("}", 5)); (err == nil) != valid {
					t.Errorf("request() = %v, want valid %t", err, valid)
				}
			}
		})
	}
	group.Wait()
}

func TestJudgeForgetsItsBody(t *testing.T) {
	p := &judges{}
	j := p.get()
	j.digest([]any{true})
	p.put(j)
	if j.verdicts != nil || j.digests != nil {
		t.Errorf("a judge in the pool remembers %v and %v", j.verdicts, j.digests)
	}
}

// The copies of the schemas are made once for many bodies.
func TestJudgeIsUsedAgain(t *testing.T) {
	schema := checkerOf(t, postSchema(`true`)).body.content["application/json"]
	p := judgesOf(schema)
	for name, use := range map[string]func(){
		"check":   func() { check(schema, nil, nil) },
		"refusal": func() { p.refusal(schema, nil) },
		"accepts": func() { p.accepts(schema, nil) },
	} {
		t.Run(name, func(t *testing.T) {
			for range 100 { // a sync.Pool may drop what it is given
				use()
				if p.pool.Get() != nil {
					return
				}
			}
			t.Error("no judge was given back")
		})
	}
}

func post(c *checker, body string) error {
	r := httptest.NewRequest(http.MethodPost, "/a", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	_, err := c.request(r, nil)
	return err
}

func TestAllowedValues(t *testing.T) {
	tests := []struct {
		schema, value string
		want          []string
	}{
		{`{"const":1}`, `1.0`, nil},
		{`{"const":100}`, `1e2`, nil},
		{`{"const":1e5000}`, `1`, []string{"body  must be the allowed value"}},
		{`{"const":1}`, `"1"`, []string{"body  must be the allowed value"}},
		{`{"const":null}`, `null`, nil},
		{`{"const":null}`, `false`, []string{"body  must be the allowed value"}},
		{`{"enum":["a",{"b":[1,{"c":2}]}]}`, `{"b":[1.0,{"c":2}]}`, nil},
		{`{"enum":["a",{"b":[1,{"c":2}]}]}`, `{"b":[1,{"c":3}]}`, []string{"body  must be one of the allowed values"}},
		{`{"enum":["a",1]}`, `"a"`, nil},
		{`{"enum":["a",1]}`, `"b"`, []string{"body  must be one of the allowed values"}},
		{`{"enum":[[1,2]]}`, `[2,1]`, []string{"body  must be one of the allowed values"}},
		{`{"enum":[1,2],"const":2}`, `1`, []string{"body  must be the allowed value"}},
		{`{"enum":[1],"const":2}`, `2`, []string{"body  must be one of the allowed values"}},
		{`{"items":{"enum":[1,2]}}`, `[1,3,2]`, []string{"body /1 must be one of the allowed values"}},
		{`{"not":{"enum":[1]}}`, `1`, []string{"body  is invalid"}},
	}
	for _, test := range tests {
		c := checkerOf(t, postSchema(test.schema))
		r := httptest.NewRequest(http.MethodPost, "/a", strings.NewReader(test.value))
		r.Header.Set("Content-Type", "application/json")
		_, err := c.request(r, nil)
		if test.want == nil {
			if err != nil {
				t.Errorf("%s refuses %s: %v", test.schema, test.value, err)
			}
			continue
		}
		wantFields(t, err, test.want...)
	}
}

// Compared one by one, 2000 numbers with 2000 allowed values take over a second.
func TestAllowedValuesAreNotComparedOneByOne(t *testing.T) {
	allowed := strings.TrimSuffix(strings.Repeat("2,", 1999), ",")
	numbers := strings.TrimSuffix(strings.Repeat("1e999,", 2000), ",")
	c := checkerOf(t, postSchema(`{"items":{"enum":[`+allowed+`,1e999]}}`))
	r := httptest.NewRequest(http.MethodPost, "/a", strings.NewReader("["+numbers+"]"))
	r.Header.Set("Content-Type", "application/json")
	start := time.Now()
	if _, err := c.request(r, nil); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > time.Second {
		t.Errorf("4 million pairs took %v", took)
	}
}

// recordingPattern is a pattern that records what it is asked to match, and matches what does not hold an x.
type recordingPattern struct{ texts *[]string }

func (recordingPattern) String() string { return "recording" }
func (p recordingPattern) MatchString(text string) bool {
	*p.texts = append(*p.texts, text)
	return !strings.Contains(text, "x")
}

// What is refused by a keyword without subschemas costs none of the time their patterns take, and nothing is
// judged after the first thing found wrong.
func TestNothingIsJudgedPastTheFirstFailure(t *testing.T) {
	const p = `{"pattern":"p"}`
	tests := []struct {
		name, schema, body string
		want               string   // the failure
		matched            []string // what a pattern is asked to match, each once
	}{
		{"pattern beside the bound", `{"maxLength":2,"pattern":"p"}`, `"abc"`, "body  must have at most 2 characters", nil},
		{"$ref", `{"maxLength":2,"$ref":"#/components/schemas/P"}`, `"abc"`, "body  must have at most 2 characters", nil},
		{"allOf", `{"maxLength":2,"allOf":[` + p + `]}`, `"abc"`, "body  must have at most 2 characters", nil},
		{"anyOf", `{"maxLength":2,"anyOf":[` + p + `]}`, `"abc"`, "body  must have at most 2 characters", nil},
		{"oneOf", `{"maxLength":2,"oneOf":[` + p + `]}`, `"abc"`, "body  must have at most 2 characters", nil},
		{"not", `{"maxLength":2,"not":` + p + `}`, `"abc"`, "body  must have at most 2 characters", nil},
		{"if", `{"maxLength":2,"if":` + p + `}`, `"abc"`, "body  must have at most 2 characters", nil},
		{"a type", `{"type":"integer","allOf":[` + p + `]}`, `"abc"`, "body  must be integer", nil},
		{"an enum", `{"enum":["a"],"allOf":[` + p + `]}`, `"abc"`, "body  must be one of the allowed values", nil},
		{"a format", `{"format":"uuid","allOf":[` + p + `]}`, `"abc"`, "body  must be a valid uuid", nil},
		{"too many items", `{"maxItems":1,"items":` + p + `,"contains":` + p + `}`, `["a","b"]`, "body  must have at most 1 items", nil},
		{"duplicates", `{"uniqueItems":true,"items":` + p + `}`, `["a","a"]`, "body  must not have duplicate items", nil},
		{"a missing member", `{"required":["r"],"properties":{"a":` + p + `}}`, `{"a":"a"}`, `body  is missing the property "r"`, nil},
		{"items", `{"items":` + p + `}`, `["a","x","b"]`, "body /1 does not match the required pattern", []string{"a", "x"}},
		{"members", `{"additionalProperties":` + p + `}`, `{"a":"a","b":"x","c":"c"}`, "body /b does not match the required pattern", []string{"a", "x"}},
		{"unevaluated items", `{"prefixItems":[true],"unevaluatedItems":` + p + `}`, `["a","x","x","x","x"]`, "body /1 does not match the required pattern", []string{"x"}},
		{"unevaluated items after another failure", `{"anyOf":[false],"unevaluatedItems":` + p + `}`, `["a"]`, "body  must match an allowed schema", nil},
		{"items of then", `{"if":true,"then":{"items":{"properties":{"k":` + p + `}}}}`, `[{"k":"a"},{"k":"x"},{"k":"b"}]`,
			"body /1/k does not match the required pattern", []string{"a", "x"}},
		{"the next of allOf", `{"allOf":[{"minLength":9},` + p + `]}`, `"abc"`, "body  must have at least 9 characters", nil},
		{"a name ahead of the patterns for names", `{"propertyNames":{"maxLength":2},"patternProperties":{"p":true}}`, `{"a":1,"abc":1,"b":1}`,
			"body  has an invalid property name", []string{"a"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c := checkerOf(t, documentOfBody("application/json", test.schema, `"P":`+p))
			var texts []string
			var record func(*jsonschema.Schema)
			record = func(s *jsonschema.Schema) {
				if s == nil {
					return
				}
				if s.Pattern != nil {
					s.Pattern = recordingPattern{&texts}
				}
				for _, judge := range s.PatternProperties {
					s.PatternProperties = map[jsonschema.Regexp]*jsonschema.Schema{recordingPattern{&texts}: judge}
				}
				for _, below := range append(slices.Concat(s.AllOf, s.AnyOf, s.OneOf), s.Ref, s.Not, s.If, s.Then, s.Items2020, s.Contains, s.UnevaluatedItems) {
					record(below)
				}
				if additional, ok := s.AdditionalProperties.(*jsonschema.Schema); ok {
					record(additional)
				}
				for _, property := range s.Properties {
					record(property)
				}
			}
			record(c.body.content["application/json"])

			wantFields(t, post(c, test.body), test.want)

			// Once for the verdict, and twice to find where the failure is and what it is.
			if len(texts) > 3*len(test.matched) {
				t.Errorf("matched %q, want each of %q at most three times", texts, test.matched)
			}
			slices.Sort(texts)
			if got := slices.Compact(texts); !slices.Equal(got, test.matched) {
				t.Errorf("matched %q, want %q", got, test.matched)
			}
		})
	}
}

// The first of the schemas that refuse one member is the same every time, though the patterns are in no order.
func TestTheSchemasOfOneMemberAreJudgedInOrder(t *testing.T) {
	c := checkerOf(t, postSchema(`{"patternProperties":{"a":{"minLength":2},"a.*":{"minLength":3},"a.?":{"minLength":4}}}`))
	for range 50 {
		wantFields(t, post(c, `{"a":""}`), "body /a must have at least 2 characters")
	}
}

// The first of the parts left unevaluated is the same every time, though the library gives them in no order.
func TestUnevaluatedPartsAreListedInOrder(t *testing.T) {
	refused := strings.TrimSuffix(strings.Repeat(`"s",`, 30), ",")
	c := checkerOf(t, postSchema(`{"properties":{"l":{"prefixItems":[true,true],"unevaluatedItems":{"type":"integer"}}},"unevaluatedProperties":{"type":"object"}}`))
	for range 20 {
		wantFields(t, post(c, `{"l":[0,0,0,`+refused+`]}`), "body /l/3 must be integer")
		wantFields(t, post(c, `{"z":0,"b":0,"a":{},"l":[]}`), "body /b must be object")
	}
}
