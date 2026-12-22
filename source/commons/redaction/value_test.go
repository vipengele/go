package redaction

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"testing"
)

// valueRedactions are the Rule sets the cross-check runs every document under.
func valueRedactions() map[string]Redaction {
	token := regexp.MustCompile(`tok_[a-z0-9]+`)
	return map[string]Redaction{
		"name":     NewRedaction().Keys("password", "Authorization"),
		"path":     NewRedaction().Add(NewRule(Path("$*.patient.*.name"), Marker("name"))),
		"mask":     NewRedaction().Add(NewRule(Path("$.tags"), Mask("tag"))).Add(NewRule(Path("$.patient"), Partial("patient"))),
		"patterns": NewRedaction().Pattern("token", token, nil).Prefixes("sk-", "ghp_"),
		"escaped":  NewRedaction().Prefixes("Token\t", `api_key="`),
		"numbers":  NewRedaction().Prefixes("12", "41").Payment(),
		"partial":  NewRedaction().Add(NewRule(Pattern(regexp.MustCompile(`\d{10}`), nil), Partial("id"))),
		"emitted": NewRedaction().Prefixes("ghp_").Add(NewRule(Path("$['ghp_[REDACTED]']"), Marker("p"))).
			Add(NewRule(Path("$.n['ghp_[REDACTED]'].a"), Marker("a"))).Add(NewRule(Path("$.n.ghp_abc.b"), Marker("b"))),
		"first": NewRedaction().Add(NewRule(Path("$.a"), Mask("a"))).Keys("a"),
	}
}

// TestValueAgreesWithJSONBytes pins that Value redacts a decoded document as JSONBytes redacts its
// bytes: the decoded results are equal and both report the same replacement.
func TestValueAgreesWithJSONBytes(t *testing.T) {
	docs := []string{
		`{"password":"x","user":"u","n":1.50,"big":123456789012345678901234567890}`,
		`{"patient":{"name":"A"},"visit":{"patient":{"address":{"name":"B"}}},"patients":{"name":"C"}}`,
		`{"patients":[{"name":"Ann","age":3},[{"name":"Bo"}]],"tags":["abcdef",12345,{"a":1},["xyz",true,null]]}`,
		`{"patient":{"name":"Ann","ids":[1,2]},"other":{}}`,
		`{"a":["secret",5,{"b":1}],"msg":"use tok_abc123 and sk-live-1 now","tok_abc123":1}`,
		`{"Authorization":"Bearer x","h":{"Authorization":["a","b"]},"e":"\u00e9 \"q\" <b>","f":1e3}`,
		`["tok_zz9",{"password":null},"plain",0,false]`,
		`{"a":"\u0067hp_abcdef1234","b":"ghp_abc\/def123","c":"ok \/ \u00e9"}`,
		`{"note":"use Token\tabc123 now","b":"api_key=\"abc123\"","c":"Token\t","d":"a\tb"}`,
		`{"count":1234,"card":4111111111111111,"id":1234567890,"m":4100,"s":"1234"}`,
		`{"ghp_abc":"visible","n":{"ghp_abc":{"a":1,"b":[2],"c":3}}}`,
		`"sk-abc"`,
		`17`,
		`null`,
	}
	for name, red := range valueRedactions() {
		r := New(red)
		for _, doc := range docs {
			out, wantRedacted, err := r.JSONBytes([]byte(doc))
			if err != nil {
				t.Fatalf("%s: JSONBytes(%s): %v", name, doc, err)
			}
			want, err := decodeJSON(out)
			if err != nil {
				t.Fatal(err)
			}
			in, err := decodeJSON([]byte(doc))
			if err != nil {
				t.Fatal(err)
			}
			got, err := r.Value(in)
			if err != nil {
				t.Fatalf("%s: Value(%s): %v", name, doc, err)
			}
			if !reflect.DeepEqual(got.Value, want) || got.Redacted != wantRedacted {
				t.Errorf("%s: Value(%s) = %v, %v, want %v, %v", name, doc, got.Value, got.Redacted, want, wantRedacted)
			}
		}
	}
}

// TestValueDoesNotChangeItsInput pins that Value returns a copy: the input is equal to its deep
// copy afterwards.
func TestValueDoesNotChangeItsInput(t *testing.T) {
	r := New(NewRedaction().Keys("password").Add(NewRule(Path("$.tags"), Mask("tag"))))
	doc := `{"password":"x","tags":["abc",["def"]],"n":{"password":[1],"k":"v"}}`
	in, _ := decodeJSON([]byte(doc))
	before, _ := decodeJSON([]byte(doc))
	got, err := r.Value(in)
	if err != nil || !got.Redacted {
		t.Fatalf("Value = %v, %v", got, err)
	}
	if !reflect.DeepEqual(in, before) {
		t.Errorf("input changed to %v, want %v", in, before)
	}
}

// TestValueRedactsHeaderAndValuesShapes pins that named map types are walked and returned as the
// type they are: a header name a Rule names, a path to a header, and content in unclaimed lists.
func TestValueRedactsHeaderAndValuesShapes(t *testing.T) {
	r := New(NewRedaction().Keys("Authorization").Add(NewRule(Path("$['Set-Cookie']"), Marker("cookie"))).
		Pattern("token", regexp.MustCompile(`tok_[a-z0-9]+`), nil))
	h := http.Header{"Authorization": {"Bearer a", "Bearer b"}, "Set-Cookie": {"s=1", "t=2"}, "X": {"see tok_abc1", "ok"}}
	got, err := r.Value(h)
	if err != nil || !got.Redacted {
		t.Fatalf("Value(header) = %v, %v", got, err)
	}
	out, ok := got.Value.(http.Header)
	if !ok {
		t.Fatalf("Value(header) is a %T, want http.Header", got.Value)
	}
	for _, k := range []string{"Authorization", "Set-Cookie"} {
		if len(out[k]) != 2 || out[k][0] == h[k][0] || out[k][1] == h[k][1] {
			t.Errorf("%s = %v, want each element replaced", k, out[k])
		}
	}
	if out["X"][0] == h["X"][0] || out["X"][1] != "ok" {
		t.Errorf("X = %v, want the token replaced and ok kept", out["X"])
	}
	if h["Authorization"][0] != "Bearer a" || h["X"][0] != "see tok_abc1" {
		t.Errorf("input header changed: %v", h)
	}

	q := url.Values{"Authorization": {"x"}, "q": {"fine"}}
	got, err = r.Value(q)
	if v, ok := got.Value.(url.Values); err != nil || !ok || v["Authorization"][0] == "x" || v["q"][0] != "fine" {
		t.Errorf("Value(values) = %v, %v", got, err)
	}

	got, err = r.Value(bag{"Authorization": "x", "q": "fine"})
	if m, ok := got.Value.(bag); err != nil || !ok || !got.Redacted || m["Authorization"] != "[REDACTED]" || m["q"] != "fine" {
		t.Errorf("Value(bag) = %v, %v", got, err)
	}

	got, err = r.Value(map[string]string{"Authorization": "x", "q": "fine"})
	if m, ok := got.Value.(map[string]string); err != nil || !ok || m["Authorization"] == "x" || m["q"] != "fine" {
		t.Errorf("Value(map[string]string) = %v, %v", got, err)
	}
}

// TestValueReportsNothingReplaced pins that a value no Rule claims is returned equal with nothing
// reported replaced.
func TestValueReportsNothingReplaced(t *testing.T) {
	r := New(NewRedaction().Keys("password"))
	in := map[string]any{"a": []any{1.5, "x", nil, true}, "b": map[string]any{}}
	got, err := r.Value(in)
	if err != nil || got.Redacted || !reflect.DeepEqual(got.Value, in) {
		t.Errorf("Value = %v, %v", got, err)
	}
}

// TestValueRedactsUnclaimedScalars pins what the content Rules make of an unclaimed string or number,
// and that redacting the result again changes nothing: a token after a prefix JSON writes with an
// escape marks the whole string, and a token after a prefix in a number marks the whole number.
func TestValueRedactsUnclaimedScalars(t *testing.T) {
	partial := NewRedaction().Add(NewRule(Pattern(regexp.MustCompile(`\d{10}`), nil), Partial("id")))
	for name, tt := range map[string]struct {
		red      Redaction
		in, want any
	}{
		"tab prefix":        {NewRedaction().Prefixes("Token\t"), "use Token\tabc123 now", "[REDACTED]"},
		"quote prefix":      {NewRedaction().Prefixes(`api_key="`), `api_key="abc123"`, "[REDACTED]"},
		"number and prefix": {NewRedaction().Prefixes("12"), json.Number("1234"), "[REDACTED]"},
		"float and prefix":  {NewRedaction().Prefixes("12"), 1234.0, "[REDACTED]"},
		"card and prefix":   {NewRedaction().Prefixes("41").Payment(), json.Number("4111111111111111"), "[REDACTED]"},
		"masked prefix":     {NewRedaction().Add(NewRule(Prefix("12"), Mask("id"))), json.Number("1234"), "[REDACTED:id]"},
		"prefix alone":      {NewRedaction().Prefixes("12"), json.Number("12"), json.Number("12")},
		"partial number":    {partial, json.Number("1234567890"), "12*******0"},
		"partial float":     {partial, 1234567890.0, "12*******0"},
	} {
		r := New(tt.red)
		got, err := r.Value(map[string]any{"n": tt.in})
		want := map[string]any{"n": tt.want}
		if err != nil || !reflect.DeepEqual(got.Value, want) || got.Redacted != (tt.in != tt.want) {
			t.Errorf("%s: Value = %v, %v, want %v", name, got, err, want)
		}
		again, err := r.Value(got.Value)
		if err != nil || !reflect.DeepEqual(again.Value, want) || again.Redacted {
			t.Errorf("%s: second Value = %v, %v, want it unchanged", name, again, err)
		}
	}
}

// TestValuePathNamesAKeyAsWrittenOrAsRedacted pins that a path claims the value of a key a Rule
// redacts by either spelling of the key, at any level, so redacting the result again changes nothing.
func TestValuePathNamesAKeyAsWrittenOrAsRedacted(t *testing.T) {
	for _, tt := range []struct {
		path     string
		in, want any
	}{
		{"$['ghp_[REDACTED]']", "visible", "[REDACTED:p]"},
		{"$.ghp_abc", "visible", "[REDACTED:p]"},
		{"$['ghp_[REDACTED]'].a", map[string]any{"a": "visible", "b": "kept"}, map[string]any{"a": "[REDACTED:p]", "b": "kept"}},
		{"$.ghp_abc.a", map[string]any{"a": "visible", "b": "kept"}, map[string]any{"a": "[REDACTED:p]", "b": "kept"}},
	} {
		r := New(NewRedaction().Prefixes("ghp_").Add(NewRule(Path(tt.path), Marker("p"))))
		want := map[string]any{"ghp_[REDACTED]": tt.want}
		got, err := r.Value(map[string]any{"ghp_abc": tt.in})
		if err != nil || !reflect.DeepEqual(got.Value, want) || !got.Redacted {
			t.Errorf("%s: Value = %v, %v, want %v", tt.path, got, err, want)
		}
		again, err := r.Value(got.Value)
		if err != nil || !reflect.DeepEqual(again.Value, want) || again.Redacted {
			t.Errorf("%s: second Value = %v, %v, want it unchanged", tt.path, again, err)
		}
	}
}

// TestValuePrefersARuleNamingKeysAsRedacted pins that Value picks between Rules naming a redacted key
// as written and as redacted as JSONBytes does, so redacting the result again changes nothing.
func TestValuePrefersARuleNamingKeysAsRedacted(t *testing.T) {
	for name, tt := range spellingCases() {
		t.Run(name, func(t *testing.T) {
			r := New(tt.red)
			in, err := decodeJSON([]byte(tt.in))
			if err != nil {
				t.Fatal(err)
			}
			want, err := decodeJSON([]byte(tt.want))
			if err != nil {
				t.Fatal(err)
			}
			got, err := r.Value(in)
			if err != nil || !reflect.DeepEqual(got.Value, want) || !got.Redacted {
				t.Errorf("Value(%s) = %v, %v, want %v", tt.in, got, err, want)
			}
			again, err := r.Value(got.Value)
			if err != nil || !reflect.DeepEqual(again.Value, want) || again.Redacted {
				t.Errorf("second Value = %v, %v, want it unchanged", again, err)
			}
		})
	}
}

// TestValueKeepsTheLastOfCollidingKeys pins that of the keys redacting to one name Value keeps the
// last in sorted order, whichever order the map is ranged in.
func TestValueKeepsTheLastOfCollidingKeys(t *testing.T) {
	marker := Marker("p").marker()
	for _, tt := range []struct {
		path string
		want any
	}{
		{"$.ghp_one", "second"},
		{"$.ghp_two", marker},
	} {
		t.Run(tt.path, func(t *testing.T) {
			r := New(NewRedaction().Prefixes("ghp_").Add(NewRule(Path(tt.path), Marker("p"))))
			for range 100 {
				got, err := r.Value(map[string]any{"ghp_one": "first", "ghp_two": "second"})
				want := map[string]any{"ghp_[REDACTED]": tt.want}
				if err != nil || !got.Redacted || !reflect.DeepEqual(got.Value, want) {
					t.Fatalf("Value = %v, %v, want %v", got, err, want)
				}
			}
		})
	}
}

// TestValueRefusesUnsupportedTypes pins that a value of a type Value cannot judge returns no
// content and ErrCannotRedact, at any depth.
func TestValueRefusesUnsupportedTypes(t *testing.T) {
	type s struct{ A string }
	r := New(NewRedaction().Keys("password"))
	for name, v := range map[string]any{
		"struct":    s{"x"},
		"pointer":   &s{"x"},
		"channel":   make(chan int),
		"func":      func() {},
		"int":       1,
		"nested":    map[string]any{"a": []any{s{"x"}}},
		"named map": bag{"a": s{"x"}},
		"map key":   map[int]string{1: "x"},
		"nan":       map[string]any{"a": nanValue()},
		"number":    map[string]any{"n": json.Number("oops")},
		"claimed":   map[string]any{"password": make(chan int)},
		"nonstring": []any{map[string]any{"a": struct{}{}}},
	} {
		got, err := r.Value(v)
		if !errors.Is(err, ErrCannotRedact) || got.Value != nil || got.Redacted {
			t.Errorf("%s: Value = %v, %v, want nil, ErrCannotRedact", name, got, err)
		}
	}
}

func nanValue() float64 {
	zero := 0.0
	return zero / zero
}

// labels is a named slice of strings.
type labels []string

// bag is a named map of values of any type.
type bag map[string]any

// countingMarshaler counts the calls of its MarshalJSON.
type countingMarshaler struct{ calls *int }

func (m countingMarshaler) MarshalJSON() ([]byte, error) {
	*m.calls++
	return []byte(`"x"`), nil
}

// TestValueRefusesClaimedUnsupportedTypes pins that a claim does not make a type judgeable: a value
// of an unsupported type is refused at any depth under a claimed key, and its marshaler is not called.
func TestValueRefusesClaimedUnsupportedTypes(t *testing.T) {
	type s struct{ A string }
	calls := 0
	m := countingMarshaler{&calls}
	for name, red := range map[string]Redaction{
		"marker": NewRedaction().Keys("password"),
		"mask":   NewRedaction().Add(NewRule(Name("password"), Mask("p"))),
	} {
		r := New(red)
		for _, v := range []any{
			s{"x"}, map[string]any{"a": s{"x"}}, map[string]any{"a": []any{s{"x"}}}, []any{s{"x"}},
			m, &m, map[string]any{"a": m}, []any{"x", m}, nanValue(), json.Number("x"),
		} {
			got, err := r.Value(map[string]any{"password": v})
			if !errors.Is(err, ErrCannotRedact) || got.Value != nil || got.Redacted {
				t.Errorf("%s: Value(%T) = %v, %v, want nil, ErrCannotRedact", name, v, got, err)
			}
		}
	}
	if calls != 0 {
		t.Errorf("MarshalJSON called %d times, want 0", calls)
	}
}

// TestValueKeepsTheTypeOfAClaimedSlice pins that a claimed slice comes back as the type it is, and
// a claimed named map as the marker.
func TestValueKeepsTheTypeOfAClaimedSlice(t *testing.T) {
	root := New(NewRedaction().Add(NewRule(Path("$"), Marker("root"))))
	keys := New(NewRedaction().Keys("password"))
	for name, tt := range map[string]struct {
		r        *Redactor
		in, want any
	}{
		"named":       {root, labels{"secret"}, labels{"[REDACTED:root]"}},
		"strings":     {root, []string{"secret"}, []string{"[REDACTED:root]"}},
		"header":      {root, http.Header{"A": {"secret"}}, "[REDACTED:root]"},
		"string map":  {root, map[string]string{"a": "secret"}, "[REDACTED:root]"},
		"named value": {keys, map[string]any{"password": labels{"secret"}}, map[string]any{"password": labels{"[REDACTED]"}}},
		"nil map":     {keys, map[string]any{"password": http.Header(nil)}, map[string]any{"password": "[REDACTED]"}},
	} {
		got, err := tt.r.Value(tt.in)
		if err != nil || !got.Redacted || !reflect.DeepEqual(got.Value, tt.want) {
			t.Errorf("%s: Value = %#v, %v, want %#v replaced", name, got, err, tt.want)
		}
	}
}

// TestValueKeepsNil pins that a nil slice, claimed or not, and an unclaimed nil map come back as the
// nil they are with nothing reported replaced.
func TestValueKeepsNil(t *testing.T) {
	for name, r := range map[string]*Redactor{
		"unclaimed": New(NewRedaction().Keys("password")),
		"claimed":   New(NewRedaction().Keys("Authorization")),
	} {
		for _, in := range []any{
			http.Header{"Authorization": nil},
			map[string]any{"Authorization": labels(nil)},
			map[string]any{"Authorization": []any(nil)},
			map[string]any{"a": map[string]any(nil)},
			http.Header(nil),
			[]string(nil),
		} {
			got, err := r.Value(in)
			if err != nil || got.Redacted || !reflect.DeepEqual(got.Value, in) {
				t.Errorf("%s: Value(%#v) = %#v, %v, want it equal", name, in, got, err)
			}
		}
	}
}

// TestValueBoundsNesting pins that a value nested past maxJSONDepth, such as one that holds itself,
// is refused instead of exhausting the stack, claimed or not, and that one at the limit is redacted.
func TestValueBoundsNesting(t *testing.T) {
	r := New(NewRedaction().Keys("password"))
	selfMap := map[string]any{}
	selfMap["a"] = selfMap
	selfSlice := make([]any, 1)
	selfSlice[0] = selfSlice
	slices := func(n int) any {
		var v any = "x"
		for range n {
			v = []any{v}
		}
		return v
	}
	maps := func(n int) any {
		var v any = "x"
		for range n {
			v = map[string]any{"a": v}
		}
		return v
	}
	for name, v := range map[string]any{
		"map holding itself":   selfMap,
		"slice holding itself": selfSlice,
		"slices":               slices(maxJSONDepth + 1),
		"maps":                 maps(maxJSONDepth + 1),
	} {
		for _, in := range []any{v, map[string]any{"password": v}} {
			got, err := r.Value(in)
			if !errors.Is(err, ErrCannotRedact) || got.Value != nil || got.Redacted {
				t.Errorf("%s: Value error = %v, want nil, ErrCannotRedact", name, err)
			}
		}
	}
	for name, in := range map[string]any{
		"slices":         slices(maxJSONDepth),
		"maps":           maps(maxJSONDepth),
		"claimed slices": map[string]any{"password": slices(maxJSONDepth - 1)},
		"claimed maps":   map[string]any{"password": maps(maxJSONDepth - 1)},
		// Each value gives its levels back, so siblings do not add up to the limit.
		"siblings": []any{slices(maxJSONDepth - 1), maps(maxJSONDepth - 1), map[string]any{"password": slices(maxJSONDepth - 2)}},
		"claimed sibling maps": []any{
			map[string]any{"password": map[string]any{"a": "x"}},
			map[string]any{"password": map[string]string{"a": "x"}},
			maps(maxJSONDepth - 1),
		},
	} {
		if _, err := r.Value(in); err != nil {
			t.Errorf("%s: Value at the limit = %v, want nil", name, err)
		}
	}
}

// TestValueRefusesARedactionThatIsNotJSON pins that a string whose JSON escape a prefix Rule matches
// is refused with no content, as [Redactor.JSONBytes] refuses it.
func TestValueRefusesARedactionThatIsNotJSON(t *testing.T) {
	r := New(NewRedaction().Prefixes("u0"))
	got, err := r.Value(map[string]any{"a": "\x01x0001"})
	if !errors.Is(err, ErrCannotRedact) || got.Value != nil || got.Redacted {
		t.Errorf("Value = %v, %v, want nil, ErrCannotRedact", got, err)
	}
}

// TestValueWalkRefusesACopyOfAnotherType pins that a copy that does not fit the map or slice holding
// it is refused, not dropped for the zero value of the element type.
func TestValueWalkRefusesACopyOfAnotherType(t *testing.T) {
	w := &valueWalker{r: New(NewRedaction().Keys("password"))}
	// The marker of a claimed header is a string, which a map of headers cannot hold.
	m, err := walkMap(w, map[string]http.Header{"password": {"A": {"x"}}})
	if !errors.Is(err, ErrCannotRedact) || m != nil {
		t.Errorf("walkMap = %v, %v, want nil, ErrCannotRedact", m, err)
	}
	s, err := walkSlice(w, []string{"x"}, func(any) (any, error) { return true, nil })
	if !errors.Is(err, ErrCannotRedact) || s != nil {
		t.Errorf("walkSlice = %v, %v, want nil, ErrCannotRedact", s, err)
	}
}

// TestMarshalJSONKeepsHTMLCharacters pins that <, > and & are written as they are, not as escapes.
func TestMarshalJSONKeepsHTMLCharacters(t *testing.T) {
	got, err := marshalJSON("<b>&")
	if want := `"<b>&"`; err != nil || string(got) != want {
		t.Errorf("marshalJSON = %s, %v, want %s", got, err, want)
	}
}

// TestDecodeJSONRefusesInvalidJSON pins that text that is not JSON is refused with no value.
func TestDecodeJSONRefusesInvalidJSON(t *testing.T) {
	got, err := decodeJSON([]byte(`{"a":`))
	if !errors.Is(err, ErrCannotRedact) || got != nil {
		t.Errorf("decodeJSON = %v, %v, want nil, ErrCannotRedact", got, err)
	}
}
