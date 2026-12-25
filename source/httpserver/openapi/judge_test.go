package openapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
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
		{"powers", `[1,10,100,0.1,0.01,1e999,1e-999,1.01,101]`, nil},
		{"numbers", `[1,1.0]`, []string{"body " + refused}},
		{"exponents", `[10e-1,0.1E+1]`, []string{"body " + refused}},
		{"zeros", `[0,-0.00e5]`, []string{"body " + refused}},
		{"strings", `["\u0061","a"]`, []string{"body " + refused}},
		{"empty", `[[[]],[[]]]`, []string{"body " + refused}},
		{"member orders", `[{"a":1,"b":[2,{}]},{"b":[2.0,{}],"a":1e0}]`, []string{"body " + refused}},
		{"nested", `[[1,1],{"a":[[2],[20e-1]]}]`, []string{"body /0" + refused, "body /1/a" + refused}},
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

func post(c *checker, body string) error {
	r := httptest.NewRequest(http.MethodPost, "/a", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	_, err := c.request(r, nil)
	return err
}
