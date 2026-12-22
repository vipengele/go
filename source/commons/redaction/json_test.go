package redaction

import (
	"encoding/json"
	"errors"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

// TestJSONBytesRewritesOnlyClaimedValues pins the token rewriter: the output differs from the
// input only in the values replaced, so key order, white space and number formatting survive, a
// duplicated key is redacted at each occurrence, a path claims the nodes whose whole key path it
// matches with arrays traversed, an array a Rule claims has each element claimed, an object takes
// the typed marker whole, and the first Rule that claims a node wins.
func TestJSONBytesRewritesOnlyClaimedValues(t *testing.T) {
	tests := []struct {
		name string
		red  Redaction
		in   string
		want string
	}{
		{
			name: "untouched bytes survive",
			red:  NewRedaction().Keys("password"),
			in:   "{ \"z\" : 1.0e10,\n\t\"a\":0.10, \"big\": 123456789012345678901234567890, \"e\": -0E-0, \"password\" :\"x\" , \"s\":\"\\u00e9\"}",
			want: "{ \"z\" : 1.0e10,\n\t\"a\":0.10, \"big\": 123456789012345678901234567890, \"e\": -0E-0, \"password\" :\"[REDACTED]\" , \"s\":\"\\u00e9\"}",
		},
		{
			name: "duplicate keys are each redacted",
			red:  NewRedaction().Add(NewRule(Path("$.a.secret"), Marker("s"))),
			in:   `{"a":{"secret":"one","secret":"two"},"a":{"secret":3}}`,
			want: `{"a":{"secret":"[REDACTED:s]","secret":"[REDACTED:s]"},"a":{"secret":"[REDACTED:s]"}}`,
		},
		{
			name: "wildcard matches the whole key path",
			red:  NewRedaction().Add(NewRule(Path("$*.patient.*.name"), Marker("name"))),
			in:   `{"patient":{"name":"A"},"visit":{"patient":{"address":{"name":"B"}}},"patients":{"name":"C"},"patient2":{"names":"D"}}`,
			want: `{"patient":{"name":"[REDACTED:name]"},"visit":{"patient":{"address":{"name":"[REDACTED:name]"}}},"patients":{"name":"C"},"patient2":{"names":"D"}}`,
		},
		{
			name: "an array adds no path segment",
			red:  NewRedaction().Add(NewRule(Path("$.patients.name"), Mask("name"))),
			in:   `{"patients":[{"name":"Ann","age":3},[{"name":"Bo"}]]}`,
			want: `{"patients":[{"name":"***","age":3},[{"name":"**"}]]}`,
		},
		{
			name: "a claimed array has each element claimed",
			red:  NewRedaction().Add(NewRule(Path("$.tags"), Mask("tag"))),
			in:   `{"tags":[ "abcdef" , 12345, {"a":1}, ["xyz", true, null]]}`,
			want: `{"tags":[ "******" , "*****", "[REDACTED:tag]", ["***", "[REDACTED:tag]", "[REDACTED:tag]"]]}`,
		},
		{
			name: "a marker Rule claiming an array marks each element",
			red:  NewRedaction().Keys("password"),
			in:   `{"password":[1, "two"]}`,
			want: `{"password":["[REDACTED]", "[REDACTED]"]}`,
		},
		{
			name: "a claimed object takes the typed marker whole",
			red:  NewRedaction().Add(NewRule(Path("$.patient"), Partial("patient"))),
			in:   `{"patient":{"name":"Ann","ids":[1,2]},"other":{}}`,
			want: `{"patient":"[REDACTED:patient]","other":{}}`,
		},
		{
			name: "the root is claimed by $",
			red:  NewRedaction().Add(NewRule(Path("$"), Marker("all"))),
			in:   ` {"a":1} `,
			want: ` "[REDACTED:all]" `,
		},
		{
			name: "a name Rule before a path Rule wins",
			red:  NewRedaction().Keys("address").Add(NewRule(Path("$.a.address"), Partial("p"))),
			in:   `{"a":{"address":"12 Main Street"}}`,
			want: `{"a":{"address":"[REDACTED]"}}`,
		},
		{
			name: "a path Rule before a name Rule wins",
			red:  NewRedaction().Add(NewRule(Path("$.a.address"), Partial("p"))).Keys("address"),
			in:   `{"a":{"address":"12 Main Street"},"address":"x"}`,
			want: `{"a":{"address":"12**********et"},"address":"[REDACTED]"}`,
		},
		{
			name: "content Rules apply to unclaimed strings, numbers and keys",
			red:  NewRedaction().Payment().Prefixes("ghp_").Keys("password"),
			in:   `{"note":"tok ghp_abcdef1234","ghp_secretkey":1,"password: hunter2":2,"card":[4111111111111111],"n":4111111111111111}`,
			want: `{"note":"tok ghp_[REDACTED]","ghp_[REDACTED]":1,"password: [REDACTED]":2,"card":["[REDACTED:card]"],"n":"[REDACTED:card]"}`,
		},
		{
			name: "a prefix is found through a unicode escape",
			red:  NewRedaction().Prefixes("ghp_"),
			in:   `{"note":"\u0067hp_abcdef1234"}`,
			want: `{"note":"ghp_[REDACTED]"}`,
		},
		{
			name: "an escaped slash does not end a redacted secret",
			red:  NewRedaction().Prefixes("ghp_"),
			in:   `{"note":"ghp_abc\/def123"}`,
			want: `{"note":"ghp_[REDACTED]"}`,
		},
		{
			name: "a prefix holding a tab marks the whole string",
			red:  NewRedaction().Prefixes("Token\t"),
			in:   `{"note":"use Token\tabc123 now","b":"Token\t"}`,
			want: `{"note":"[REDACTED]","b":"Token\t"}`,
		},
		{
			name: "a prefix holding a quote marks the whole string",
			red:  NewRedaction().Prefixes(`api_key="`),
			in:   `{"note":"api_key=\"abc123\""}`,
			want: `{"note":"[REDACTED]"}`,
		},
		{
			name: "a prefix Rule before a pattern Rule marks a number both match",
			red:  NewRedaction().Prefixes("41").Payment(),
			in:   `{"n":4111111111111111,"m":4100}`,
			want: `{"n":"[REDACTED]","m":"[REDACTED]"}`,
		},
		{
			name: "a prefix Rule after a pattern Rule marks only a number the pattern leaves",
			red:  NewRedaction().Payment().Prefixes("41"),
			in:   `{"n":4111111111111111,"m":4100}`,
			want: `{"n":"[REDACTED:card]","m":"[REDACTED]"}`,
		},
		{
			name: "a partial pattern Rule rewrites a number",
			red:  NewRedaction().Add(NewRule(Pattern(regexp.MustCompile(`\d{10}`), nil), Partial("id"))),
			in:   `{"n":1234567890}`,
			want: `{"n":"12*******0"}`,
		},
		{
			name: "a number two pattern Rules match takes the first one's marker",
			red: NewRedaction().Add(NewRule(Pattern(regexp.MustCompile(`\d{10}`), nil), Partial("id"))).
				Pattern("any", regexp.MustCompile(`\d{4,}`), nil),
			in:   `{"n":1234567890}`,
			want: `{"n":"[REDACTED:id]"}`,
		},
		{
			name: "a number whose kept digits a Rule finds takes the marker",
			red:  NewRedaction().Add(NewRule(Pattern(regexp.MustCompile(`\d+`), nil), Partial("id"))),
			in:   `{"n":1234567890}`,
			want: `{"n":"[REDACTED:id]"}`,
		},
		{
			name: "a path names the key as written",
			red:  NewRedaction().Prefixes("ghp_").Add(NewRule(Path("$.ghp_abcdef"), Marker("p"))),
			in:   `{"ghp_abcdef":"v"}`,
			want: `{"ghp_[REDACTED]":"[REDACTED:p]"}`,
		},
		{
			name: "a path names the key as redacted",
			red:  NewRedaction().Prefixes("ghp_").Add(NewRule(Path("$['ghp_[REDACTED]']"), Marker("p"))),
			in:   `{"ghp_abc":"visible"}`,
			want: `{"ghp_[REDACTED]":"[REDACTED:p]"}`,
		},
		{
			name: "a nested path names each key as written or as redacted",
			red: NewRedaction().Prefixes("ghp_").
				Add(NewRule(Path("$['ghp_[REDACTED]'].a"), Marker("a"))).
				Add(NewRule(Path("$.ghp_abc.b"), Marker("b"))).
				Add(NewRule(Path("$*['ghp_[REDACTED]'].ghp_def"), Marker("c"))),
			in:   `{"ghp_abc":{"a":1,"b":2,"ghp_def":3,"d":4}}`,
			want: `{"ghp_[REDACTED]":{"a":"[REDACTED:a]","b":"[REDACTED:b]","ghp_[REDACTED]":"[REDACTED:c]","d":4}}`,
		},
		{
			name: "the first Rule wins whichever spelling of the key its path names",
			red: NewRedaction().Prefixes("ghp_").
				Add(NewRule(Path("$['ghp_[REDACTED]']"), Marker("redacted"))).
				Add(NewRule(Path("$.ghp_abc"), Marker("written"))),
			in:   `{"ghp_abc":"v"}`,
			want: `{"ghp_[REDACTED]":"[REDACTED:redacted]"}`,
		},
	}
	for name, tt := range spellingCases() {
		tests = append(tests, struct {
			name string
			red  Redaction
			in   string
			want string
		}{name, tt.red, tt.in, tt.want})
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := New(tt.red)
			out, redacted, err := r.JSONBytes([]byte(tt.in))
			if err != nil {
				t.Fatalf("JSONBytes(%s) error = %v", tt.in, err)
			}
			if string(out) != tt.want || !redacted {
				t.Errorf("JSONBytes(%s) = %s, %v, want %s, true", tt.in, out, redacted, tt.want)
			}
			again, redacted, err := r.JSONBytes(out)
			if err != nil || string(again) != string(out) || redacted {
				t.Errorf("JSONBytes(%s) = %s, %v, %v, want it unchanged", out, again, redacted, err)
			}
		})
	}
}

// spellingCase is a document with a key a prefix Rule redacts, and what JSONBytes makes of it.
type spellingCase struct {
	red      Redaction
	in, want string
}

// spellingCases are the documents whose Rules name a redacted key as written, as redacted or both: a
// Rule claiming a node by its keys as redacted wins over one that needs a key as written, whatever
// their order, with its marker when it is the later of the two, and Rules claiming by the same
// spelling keep theirs.
func spellingCases() map[string]spellingCase {
	const emitted = "ghp_[REDACTED]"
	red := func(rules ...Rule) Redaction {
		out := NewRedaction().Prefixes("ghp_")
		for _, rule := range rules {
			out = out.Add(rule)
		}
		return out
	}
	path := func(expr, tag string) Rule { return NewRule(Path(expr), Marker(tag)) }
	name := func(key, tag string) Rule { return NewRule(Name(key), Marker(tag)) }
	return map[string]spellingCase{
		"a path as written before one as redacted": {
			red:  red(path("$.ghp_abc", "written"), path("$['ghp_[REDACTED]']", "redacted")),
			in:   `{"ghp_abc":"v"}`,
			want: `{"ghp_[REDACTED]":"[REDACTED:redacted]"}`,
		},
		"a masking path as written before one as redacted": {
			red:  red(NewRule(Path("$.ghp_abc"), Mask("written")), path("$['ghp_[REDACTED]']", "redacted")),
			in:   `{"ghp_abc":"v"}`,
			want: `{"ghp_[REDACTED]":"[REDACTED:redacted]"}`,
		},
		"a nested path as written before one as redacted": {
			red:  red(path("$.a.ghp_abc.b.c", "written"), path("$.a['ghp_[REDACTED]'].b.c", "redacted")),
			in:   `{"a":{"ghp_abc":{"b":[{"c":"v","d":1}]},"b":{"c":2}},"b":{"c":3}}`,
			want: `{"a":{"ghp_[REDACTED]":{"b":[{"c":"[REDACTED:redacted]","d":1}]},"b":{"c":2}},"b":{"c":3}}`,
		},
		"a path as written before one as redacted, after a deeper sibling": {
			red:  red(path("$.ghp_abc.c", "written"), path("$['ghp_[REDACTED]'].c", "redacted")),
			in:   `{"ghp_abc":{"a":{"b":1},"c":"v"}}`,
			want: `{"ghp_[REDACTED]":{"a":{"b":1},"c":"[REDACTED:redacted]"}}`,
		},
		"a path naming one of two keys as written before one naming both as redacted": {
			red:  red(path("$['ghp_[REDACTED]'].ghp_def", "mixed"), path("$['ghp_[REDACTED]']['ghp_[REDACTED]']", "redacted")),
			in:   `{"ghp_abc":{"ghp_def":"v"}}`,
			want: `{"ghp_[REDACTED]":{"ghp_[REDACTED]":"[REDACTED:redacted]"}}`,
		},
		"a path as written, and one to the sibling of the redacted key": {
			red:  red(path("$.ghp_abc.a", "written"), path("$.b", "b")),
			in:   `{"ghp_abc":{"a":1,"b":2},"b":3}`,
			want: `{"ghp_[REDACTED]":{"a":"[REDACTED:written]","b":2},"b":"[REDACTED:b]"}`,
		},
		"a name as redacted": {
			red:  red(name(emitted, "redacted")),
			in:   `{"ghp_abc":"visible"}`,
			want: `{"ghp_[REDACTED]":"[REDACTED:redacted]"}`,
		},
		"a name as written": {
			red:  red(name("ghp_abc", "written")),
			in:   `{"ghp_abc":"visible"}`,
			want: `{"ghp_[REDACTED]":"[REDACTED:written]"}`,
		},
		"a name as written before one as redacted": {
			red:  red(name("ghp_abc", "written"), name(emitted, "redacted")),
			in:   `{"ghp_abc":"v"}`,
			want: `{"ghp_[REDACTED]":"[REDACTED:redacted]"}`,
		},
		"a name as written before a path as redacted": {
			red:  red(name("ghp_abc", "written"), path("$['ghp_[REDACTED]']", "redacted")),
			in:   `{"ghp_abc":"v"}`,
			want: `{"ghp_[REDACTED]":"[REDACTED:redacted]"}`,
		},
		"a path as written before a name as redacted": {
			red:  red(path("$.ghp_abc", "written"), name(emitted, "redacted")),
			in:   `{"ghp_abc":"v"}`,
			want: `{"ghp_[REDACTED]":"[REDACTED:redacted]"}`,
		},
		"a name before a path, both as redacted": {
			red:  red(name(emitted, "name"), path("$['ghp_[REDACTED]']", "path")),
			in:   `{"ghp_abc":"v"}`,
			want: `{"ghp_[REDACTED]":"[REDACTED:name]"}`,
		},
		"a path before a name, both as written": {
			red:  red(path("$.ghp_abc", "path"), name("ghp_abc", "name")),
			in:   `{"ghp_abc":"v"}`,
			want: `{"ghp_[REDACTED]":"[REDACTED:path]"}`,
		},
		"a path as written before a partial one as redacted": {
			red:  red(path("$.ghp_abc", "written"), NewRule(Path("$['ghp_[REDACTED]']"), Partial("redacted"))),
			in:   `{"ghp_abc":["ABCDEFGHIJ",1234567890,true,null,{"a":1},["KLMNOPQRST"]]}`,
			want: `{"ghp_[REDACTED]":["[REDACTED:redacted]","[REDACTED:redacted]","[REDACTED:redacted]","[REDACTED:redacted]","[REDACTED:redacted]",["[REDACTED:redacted]"]]}`,
		},
		"a masking path as written before a partial one as redacted": {
			red:  red(NewRule(Path("$.ghp_abc"), Mask("written")), NewRule(Path("$['ghp_[REDACTED]']"), Partial("redacted"))),
			in:   `{"ghp_abc":"ABCDEFGHIJ"}`,
			want: `{"ghp_[REDACTED]":"[REDACTED:redacted]"}`,
		},
		"a path as written before a partial name of a key below": {
			red:  red(path("$.ghp_abc.token", "secret"), NewRule(Name("token"), Partial("display"))),
			in:   `{"ghp_abc":{"token":"ABCDEFGHIJ"},"token":"ABCDEFGHIJ"}`,
			want: `{"ghp_[REDACTED]":{"token":"[REDACTED:display]"},"token":"AB*******J"}`,
		},
		"a name as written before a masking path as redacted": {
			red:  red(name("ghp_abc", "written"), NewRule(Path("$['ghp_[REDACTED]']"), Mask("redacted"))),
			in:   `{"ghp_abc":"ABCDEFGHIJ"}`,
			want: `{"ghp_[REDACTED]":"[REDACTED:redacted]"}`,
		},
		"a partial path as redacted before one as written": {
			red:  red(NewRule(Path("$['ghp_[REDACTED]']"), Partial("redacted")), path("$.ghp_abc", "written")),
			in:   `{"ghp_abc":"ABCDEFGHIJ"}`,
			want: `{"ghp_[REDACTED]":"AB*******J"}`,
		},
		"a partial name as redacted before a name and a path as written": {
			red:  red(NewRule(Name(emitted), Partial("redacted")), name("ghp_abc", "name"), path("$.ghp_abc", "path")),
			in:   `{"ghp_abc":"ABCDEFGHIJ"}`,
			want: `{"ghp_[REDACTED]":"AB*******J"}`,
		},
		"a partial name as redacted alone": {
			red:  red(NewRule(Name(emitted), Partial("redacted"))),
			in:   `{"ghp_abc":"ABCDEFGHIJ"}`,
			want: `{"ghp_[REDACTED]":"AB*******J"}`,
		},
		"a partial path as written keeping text a pattern finds only as JSON writes it": {
			red: red(NewRule(Path("$.ghp_xyz"), Partial("p"))).
				Pattern("abc", regexp.MustCompile(`\Babc`), nil),
			in:   `{"ghp_xyz":"A\nabc` + strings.Repeat("x", 29) + `"}`,
			want: `{"ghp_[REDACTED]":"[REDACTED:p]"}`,
		},
		"a partial path as written keeping part of a match only the original holds as JSON writes it": {
			red: red(NewRule(Path("$.ghp_xyz"), Partial("p"))).
				Pattern("abc", regexp.MustCompile(`\Babcx{5}`), nil),
			in:   `{"ghp_xyz":"A\nabc` + strings.Repeat("x", 29) + `"}`,
			want: `{"ghp_[REDACTED]":"[REDACTED:p]"}`,
		},
		"a partial path as written making a match only the masked text holds as JSON writes it": {
			red: red(NewRule(Path("$.ghp_xyz"), Partial("p"))).
				Pattern("abc", regexp.MustCompile(`\Babc\*`), nil),
			in:   `{"ghp_xyz":"A\nabc` + strings.Repeat("x", 29) + `"}`,
			want: `{"ghp_[REDACTED]":"[REDACTED:p]"}`,
		},
		"a partial path as written keeping a line break no pattern finds": {
			red: red(NewRule(Path("$.ghp_xyz"), Partial("p"))).
				Pattern("abc", regexp.MustCompile(`\Babc`), nil),
			in:   `{"ghp_xyz":"A\nxyz` + strings.Repeat("x", 29) + `"}`,
			want: `{"ghp_[REDACTED]":"A\nxyz` + strings.Repeat("*", 24) + `xxxxx"}`,
		},
	}
}

// TestFirstClaimOrdersAPathRuleAgainstAName pins that a matching path Rule claims a node unless it
// comes after the Rule naming the key: only a greater index is after it.
func TestFirstClaimOrdersAPathRuleAgainstAName(t *testing.T) {
	path := Path("$").path
	for _, tt := range []struct {
		pathAt int
		want   string
	}{{0, "path"}, {1, "path"}, {2, "name"}} {
		r := &Redactor{
			keys:    map[string]Strategy{"token": Marker("name")},
			keyRule: map[string]int{"token": 1},
			paths:   []pathRule{{at: tt.pathAt, path: path, strategy: Marker("path")}},
		}
		st, at, ok := r.firstClaim(path.start(nil), true, "token")
		if !ok || st.tag != tt.want {
			t.Errorf("firstClaim with the path at %d and the name at 1 = %q, %d, %v, want %q", tt.pathAt, st.tag, at, ok, tt.want)
		}
	}
}

// TestMarkerClaimReadsNoContentRule pins that a value claimed under a marker Strategy, in JSONBytes and
// in Value, takes the marker without a content Rule reading it, as no finding changes the marker.
func TestMarkerClaimReadsNoContentRule(t *testing.T) {
	calls := 0
	// Redacting the key reads it beside a one-digit value, which four digits do not match.
	count := func(string) bool {
		calls++
		return true
	}
	r := New(NewRedaction().Add(NewRule(Path("$.n"), Marker("n"))).
		Pattern("digits", regexp.MustCompile(`\d{4}`), count))
	in, want := `{"n":"1234"}`, `{"n":"[REDACTED:n]"}`
	out, redacted, err := r.JSONBytes([]byte(in))
	if err != nil || string(out) != want || !redacted {
		t.Errorf("JSONBytes(%s) = %s, %v, %v, want %s, true", in, out, redacted, err, want)
	}
	res, err := r.Value(map[string]any{"n": "1234"})
	if err != nil || !reflect.DeepEqual(res.Value, map[string]any{"n": "[REDACTED:n]"}) || !res.Redacted {
		t.Errorf("Value = %v, %v, %v, want the marker of n, true", res.Value, res.Redacted, err)
	}
	if calls != 0 {
		t.Errorf("a pattern Rule read the claimed value %d times, want 0", calls)
	}
}

// TestJSONBytesReportsNothingReplaced pins that content no Rule claims, and content already
// redacted, is returned as it is with nothing reported replaced.
func TestJSONBytesReportsNothingReplaced(t *testing.T) {
	r := New(NewRedaction().HTTP().Keys("password").Add(NewRule(Path("$.a"), Mask("a"))))
	for _, in := range []string{
		`{"b": [1, 2.50, "x", null, true, {}]}`,
		`{"password":"[REDACTED]","a":"***"}`,
		`"plain"`,
		`0`,
	} {
		out, redacted, err := r.JSONBytes([]byte(in))
		if err != nil || string(out) != in || redacted {
			t.Errorf("JSONBytes(%s) = %s, %v, %v, want it unchanged and nothing replaced", in, out, redacted, err)
		}
	}
}

// TestJSONBytesPrefixRuleReplacesAMatchedNumber pins that a number holding a token after a prefix is
// replaced whole by the marker, a JSON string, as a marker after its first digits is not JSON.
func TestJSONBytesPrefixRuleReplacesAMatchedNumber(t *testing.T) {
	r := New(NewRedaction().Prefixes("12"))
	in, want := `{"count":1234}`, `{"count":"[REDACTED]"}`
	out, redacted, err := r.JSONBytes([]byte(in))
	if err != nil || string(out) != want || !redacted || !json.Valid(out) {
		t.Errorf("JSONBytes(%s) = %s, %v, %v, want %s, true", in, out, redacted, err, want)
	}
	again, redacted, err := r.JSONBytes(out)
	if err != nil || string(again) != want || redacted {
		t.Errorf("JSONBytes(%s) = %s, %v, %v, want it unchanged", out, again, redacted, err)
	}
}

// TestJSONBytesKeepsEscapesNothingRedacts pins that a string with nothing to redact keeps its
// escapes and bytes exactly.
func TestJSONBytesKeepsEscapesNothingRedacts(t *testing.T) {
	r := New(NewRedaction().Prefixes("ghp_"))
	in := `{"a":"\u00e9 \/ \"q\" \u003cb\u003e","b":"\u0041"}`
	out, redacted, err := r.JSONBytes([]byte(in))
	if err != nil || string(out) != in || redacted {
		t.Errorf("JSONBytes(%s) = %s, %v, %v, want it unchanged and nothing replaced", in, out, redacted, err)
	}
}

// TestJSONBytesRefusesInvalidJSON pins that bytes that are not exactly one JSON document are
// refused with ErrCannotRedact and no content, so nothing partly redacted is handed back.
func TestJSONBytesRefusesInvalidJSON(t *testing.T) {
	r := New(NewRedaction().Keys("password"))
	for _, in := range []string{
		``,
		`   `,
		`{"password":"x"`,
		`{"password":"x"}}`,
		`{"password":"x"} trailing`,
		`{"a":1} {"b":2}`,
		`{"password":}`,
		`{'a':1}`,
		`[1,]`,
		`{"a" 1}`,
		"\"\x01\"",
		`nul`,
	} {
		out, redacted, err := r.JSONBytes([]byte(in))
		if !errors.Is(err, ErrCannotRedact) || out != nil || redacted {
			t.Errorf("JSONBytes(%q) = %q, %v, %v, want nil, false, ErrCannotRedact", in, out, redacted, err)
		}
	}
}

// TestJSONBytesBoundsNesting pins that nesting past maxJSONDepth is refused with ErrCannotRedact and
// no content instead of exhausting the stack, inside a claimed value as outside one, and that nesting
// just under it is still redacted.
func TestJSONBytesBoundsNesting(t *testing.T) {
	r := New(NewRedaction().HTTP().Keys("password"))
	arrays := func(n int, inner string) string {
		return strings.Repeat("[", n) + inner + strings.Repeat("]", n)
	}
	objects := func(n int, inner string) string {
		return strings.Repeat(`{"a":`, n) + inner + strings.Repeat("}", n)
	}
	for _, in := range []string{
		strings.Repeat("[", maxJSONDepth+1),
		arrays(maxJSONDepth+1, "1"),
		strings.Repeat(`{"a":`, maxJSONDepth+1),
		objects(maxJSONDepth+1, "1"),
		strings.Repeat("[", 5_000_000),
		`{"password":` + arrays(maxJSONDepth, "1") + `}`,
		objects(maxJSONDepth-1, `{"password":[1]}`),
		`{"password":` + objects(maxJSONDepth, "1") + `}`,
		`{"password":{"a":` + arrays(maxJSONDepth-1, "1") + `}}`,
	} {
		out, redacted, err := r.JSONBytes([]byte(in))
		if !errors.Is(err, ErrCannotRedact) || out != nil || redacted {
			t.Errorf("JSONBytes(%d bytes) = %d bytes, %v, %v, want nil, false, ErrCannotRedact", len(in), len(out), redacted, err)
		}
	}
	for name, tt := range map[string]struct{ in, want string }{
		"arrays": {
			in:   arrays(maxJSONDepth-1, `"Bearer abc.def"`),
			want: arrays(maxJSONDepth-1, `"Bearer [REDACTED:credential]"`),
		},
		"objects": {
			in:   objects(maxJSONDepth-1, `{"password":"x"}`),
			want: objects(maxJSONDepth-1, `{"password":"[REDACTED]"}`),
		},
		"claimed array": {
			in:   `{"password":` + arrays(maxJSONDepth-1, `"x"`) + `}`,
			want: `{"password":` + arrays(maxJSONDepth-1, `"[REDACTED]"`) + `}`,
		},
		"claimed object": {
			in:   `{"password":` + objects(maxJSONDepth-1, `"x"`) + `,"b":1}`,
			want: `{"password":"[REDACTED]","b":1}`,
		},
		// Each claimed value gives its levels back, so siblings do not add up to the limit.
		"claimed siblings": {
			in:   `[` + strings.Repeat(`{"password":[[1],{"a":[2]}]},`, maxJSONDepth) + `0]`,
			want: `[` + strings.Repeat(`{"password":[["[REDACTED]"],"[REDACTED]"]},`, maxJSONDepth) + `0]`,
		},
		"unclaimed siblings": {
			in:   strings.Repeat(`[`, 2) + strings.Repeat(`["Bearer abc.def"],{"a":[1]},`, maxJSONDepth) + `0]]`,
			want: strings.Repeat(`[`, 2) + strings.Repeat(`["Bearer [REDACTED:credential]"],{"a":[1]},`, maxJSONDepth) + `0]]`,
		},
	} {
		out, redacted, err := r.JSONBytes([]byte(tt.in))
		if err != nil || string(out) != tt.want || !redacted {
			t.Errorf("%s: JSONBytes(%d bytes) = %d bytes, %v, %v, want %d bytes, true, nil", name, len(tt.in), len(out), redacted, err, len(tt.want))
		}
	}
}

// TestJSONRewriterCountsItsOwnNesting pins the rewriter's own bound, which holds whether or not the
// decoder applies one: started one level under maxJSONDepth, it reads one more array or object and
// refuses a second one inside it, claimed or not, naming the depth.
func TestJSONRewriterCountsItsOwnNesting(t *testing.T) {
	read := func(in string, claimed bool) error {
		r := New(NewRedaction())
		b := []byte(in)
		w := &jsonRewriter{r: r, src: b, dec: newJSONDecoder(b), paths: newPathSets(r.paths), depth: maxJSONDepth - 1}
		if claimed {
			return w.claimed(Strategy{})
		}
		return w.value(false, "", "")
	}
	for _, claimed := range []bool{false, true} {
		for _, in := range []string{`[1]`, `{"a":1}`} {
			if err := read(in, claimed); err != nil {
				t.Errorf("reading %s at the limit, claimed %v: error = %v, want nil", in, claimed, err)
			}
		}
		for _, in := range []string{`[[1]]`, `[{"a":1}]`, `{"a":[1]}`, `{"a":{"b":1}}`} {
			err := read(in, claimed)
			if !errors.Is(err, ErrCannotRedact) || !strings.Contains(err.Error(), "nesting deeper than 10000") {
				t.Errorf("reading %s past the limit, claimed %v: error = %v, want the nesting refused", in, claimed, err)
			}
		}
	}
}

// TestJSONRewriterStartStopsAtTheEnd pins that the start of a token is searched for no further than
// the end of the source.
func TestJSONRewriterStartStopsAtTheEnd(t *testing.T) {
	w := &jsonRewriter{src: []byte("1 ,\n")}
	if got := w.start(1); got != 4 {
		t.Errorf("start(1) = %d, want 4", got)
	}
}

// TestJSONBytesRefusesARedactionThatIsNotJSON pins that a string whose JSON escape a prefix Rule
// matches is refused with no content, as a marker inside the escape leaves no valid JSON.
func TestJSONBytesRefusesARedactionThatIsNotJSON(t *testing.T) {
	r := New(NewRedaction().Prefixes("u0"))
	out, redacted, err := r.JSONBytes([]byte(`{"a":"\u0001x0001"}`))
	if !errors.Is(err, ErrCannotRedact) || out != nil || redacted {
		t.Fatalf("JSONBytes = %q, %v, %v, want nil, false, ErrCannotRedact", out, redacted, err)
	}
	if want := "a redacted value at byte 5 is not JSON"; !strings.Contains(err.Error(), want) {
		t.Errorf("JSONBytes error = %v, want it to hold %q", err, want)
	}
}

// TestJSONBytesRedactsDeepClaimedArray pins that a long string deep inside a claimed array is
// rewritten by the Rule's Strategy, with the brackets and white space around it as they are.
func TestJSONBytesRedactsDeepClaimedArray(t *testing.T) {
	const depth, runes = 9000, 100_000
	r := New(NewRedaction().Add(NewRule(Path("$.tags"), Mask("tag"))))
	doc := func(s string) string {
		return `{"tags": ` + strings.Repeat("[ ", depth) + `"` + s + `"` + strings.Repeat(" ]", depth) + `}`
	}
	out, redacted, err := r.JSONBytes([]byte(doc(strings.Repeat("a", runes))))
	if err != nil || !redacted {
		t.Fatalf("JSONBytes = %v, %v, want true, nil", redacted, err)
	}
	if want := doc(strings.Repeat("*", runes)); string(out) != want {
		t.Errorf("JSONBytes = %d bytes, want the string masked in %d bytes", len(out), len(want))
	}
}

// BenchmarkJSONBytesDeepWildcard measures a Rule with a wildcard over a chain of nested objects,
// whose cost per object does not grow with the depth of the object.
func BenchmarkJSONBytesDeepWildcard(b *testing.B) {
	const depth = 5000
	r := New(NewRedaction().Add(NewRule(Path("$*.password"), Mask("password"))))
	doc := []byte(strings.Repeat(`{"a":`, depth) + `{"password":"x"}` + strings.Repeat("}", depth))
	b.SetBytes(int64(len(doc)))
	b.ReportAllocs()
	for b.Loop() {
		if _, redacted, err := r.JSONBytes(doc); err != nil || !redacted {
			b.Fatalf("JSONBytes = %v, %v, want true, nil", redacted, err)
		}
	}
}

// FuzzJSON checks that the token rewriter never panics, keeps valid JSON valid, redacts its own
// output to itself and refuses every input that is not valid JSON with ErrCannotRedact.
func FuzzJSON(f *testing.F) {
	for _, seed := range []string{
		`{"a":1}`,
		`{"Authorization":"Bearer abc.def","cookie":["a","b"],"n":1.0e10}`,
		`{"patient":{"name":"Ann","ssn":"123-45-6789"},"visit":{"patient":{"x":{"name":"Bo"}}}}`,
		`[{"card":4111111111111111},"4111 1111 1111 1111",{"email":"a@b.com"}]`,
		`{"tags":[["x",{"y":null}],true],"s":"\u0067hp_abc\n password: x"}`,
		`{"ghp_abcdef":"ghp_abcdef","a":{"a":{"a":[]}}}`,
		`"[REDACTED:card]"`,
		` 123456789012345678901234567890 `,
		`{"a":1}x`,
		`{"a":`,
		``,
	} {
		f.Add([]byte(seed))
	}
	r := New(NewRedaction().HTTP().Identity().Payment().Prefixes("ghp_").
		Add(NewRule(Path("$*.patient.*.name"), Partial("name"))).
		Add(NewRule(Path("$.tags"), Mask("tag"))).
		Add(NewRule(Path("$.a.a"), Marker("a"))).
		Add(NewRule(Name("s"), Mask("s"))))
	f.Fuzz(func(t *testing.T, in []byte) {
		out, redacted, err := r.JSONBytes(in)
		if !json.Valid(in) {
			if !errors.Is(err, ErrCannotRedact) || out != nil || redacted {
				t.Fatalf("JSONBytes(%q) = %q, %v, %v, want nil, false, ErrCannotRedact", in, out, redacted, err)
			}
			return
		}
		if err != nil {
			t.Fatalf("JSONBytes(%q) error = %v", in, err)
		}
		if !json.Valid(out) {
			t.Fatalf("JSONBytes(%q) = %q, not valid JSON", in, out)
		}
		if redacted == (string(out) == string(in)) {
			t.Fatalf("JSONBytes(%q) = %q, redacted %v", in, out, redacted)
		}
		if again, redacted, err := r.JSONBytes(out); err != nil || string(again) != string(out) || redacted {
			t.Fatalf("JSONBytes(%q) = %q, %v, %v, want it unchanged", out, again, redacted, err)
		}
	})
}
