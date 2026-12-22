package redaction

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestRedactorLineText(t *testing.T) {
	r := New(NewRedaction().HTTP().Prefixes("ghp_", "sk-").Keys("X-Api-Key"))
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"tool prefix", "token ghp_abc123/+=.~-_ end", "token ghp_[REDACTED] end"},
		{"second tool prefix", "key=sk-XYZ", "key=sk-[REDACTED]"},
		{"bare prefix untouched", "the ghp_ prefix", "the ghp_ prefix"},
		{"prefix at end untouched", "ends with ghp_", "ends with ghp_"},
		{"bearer", "sent Bearer abc.def-ghi now", "sent Bearer [REDACTED:credential] now"},
		{"basic", "sent Basic dXNlcjpwYXNz= now", "sent Basic [REDACTED:credential] now"},
		{"bare bearer untouched", "a Bearer  token", "a Bearer  token"},
		{"http header", "Authorization: Bearer abc", "Authorization: [REDACTED:credential]"},
		{"header case-insensitive", "authorization: secret value", "authorization: [REDACTED:credential]"},
		{"proxy header", "Proxy-Authorization: Basic xyz", "Proxy-Authorization: [REDACTED:credential]"},
		{"cookie", "Cookie: a=b; c=d", "Cookie: [REDACTED:credential]"},
		{"set-cookie", "SET-COOKIE: sid=1; Path=/", "SET-COOKIE: [REDACTED:credential]"},
		{"tool header", "x-api-key: 12345", "x-api-key: [REDACTED]"},
		{"header value ends at line end", "Cookie: a=b\nnext line", "Cookie: [REDACTED:credential]\nnext line"},
		{"nothing to redact", "plain text", "plain text"},
		{"name after a space", "sent Cookie: a=b", "sent Cookie: [REDACTED:credential]"},
		{"name after a tab", "\tCookie: a=b", "\tCookie: [REDACTED:credential]"},
		{"name after a quote", `"Authorization: x"`, `"Authorization: [REDACTED:credential]`},
		{"name after a brace", "{Cookie: a=b}", "{Cookie: [REDACTED:credential]"},
		{"name after a comma", "a,Cookie: a=b", "a,Cookie: [REDACTED:credential]"},
		{"name after an equals sign", "h=Authorization: x", "h=Authorization: [REDACTED:credential]"},
		{"name after an escaped newline", `a\nCookie: x`, `a\nCookie: [REDACTED:credential]`},
		{"longer name ending in a name", "X-Authorization: v", "X-Authorization: v"},
		{"longer cookie name", "X-Cookie: v", "X-Cookie: v"},
		{"name after an underscore", "my_cookie: v", "my_cookie: v"},
		{"name after a letter", "xAuthorization: v", "xAuthorization: v"},
		{"name after a digit", "2Cookie: v", "2Cookie: v"},
		{"name after an upper-case escape letter", `a\NCookie: v`, `a\NCookie: v`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := r.lineAs(tt.in, shapeText); got != tt.want {
				t.Errorf("line(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestRedactorLineJSON(t *testing.T) {
	r := New(NewRedaction().HTTP().Prefixes("ghp_"))
	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			"header in a string ends at the closing quote",
			`{"msg":"Authorization: Bearer abc","n":1}`,
			`{"msg":"Authorization: [REDACTED:credential]","n":1}`,
		},
		{
			"escaped quote does not end the value",
			`{"msg":"Cookie: a=\"b\" c","n":1}`,
			`{"msg":"Cookie: [REDACTED:credential]","n":1}`,
		},
		{
			"header key",
			`{"AUTHORIZATION":"secret","n":1}`,
			`{"AUTHORIZATION":"[REDACTED:credential]","n":1}`,
		},
		{
			"prefix",
			`{"msg":"use ghp_abc","n":1}`,
			`{"msg":"use ghp_[REDACTED]","n":1}`,
		},
		{"longer key ending in a name", `{"X-Cookie":"v","n":1}`, `{"X-Cookie":"v","n":1}`},
		{"longer authorization key", `{"X-Authorization":"v"}`, `{"X-Authorization":"v"}`},
		{"longer name in a string", `{"msg":"X-Authorization: v"}`, `{"msg":"X-Authorization: v"}`},
		{"name after a letter in a string", `{"msg":"aCookie: v"}`, `{"msg":"aCookie: v"}`},
		{"name after a space in a string", `{"msg":"sent Cookie: v","n":1}`, `{"msg":"sent Cookie: [REDACTED:credential]","n":1}`},
		{"name after an escaped newline", `{"msg":"a\nCookie: v","n":1}`, `{"msg":"a\nCookie: [REDACTED:credential]","n":1}`},
		{"name after an escaped return", `{"msg":"a\rCookie: v"}`, `{"msg":"a\rCookie: [REDACTED:credential]"}`},
		{"name after an escaped tab", `{"msg":"a\tCookie: v"}`, `{"msg":"a\tCookie: [REDACTED:credential]"}`},
		{"name after another escape", `{"msg":"a\bCookie: v"}`, `{"msg":"a\bCookie: v"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := r.lineAs(tt.in, shapeJSON)
			if got != tt.want {
				t.Errorf("line(%q) = %q, want %q", tt.in, got, tt.want)
			}
			if !json.Valid([]byte(got)) {
				t.Errorf("line(%q) = %q, not valid JSON", tt.in, got)
			}
		})
	}
}

// TestReadsMarkers pins which patterns a sweep reads again after their own claims: those with an
// assertion, those that can match the "]" that ends a marker, and those with a finder.
func TestReadsMarkers(t *testing.T) {
	for _, tt := range []struct {
		pattern string
		want    bool
	}{
		{`\d{4}`, false},
		{`ab|c+`, false},
		{`[a-z\[]`, false},
		{`[^\]]`, false},
		{`\bx`, true},
		{`x\B`, true},
		{`^x`, true},
		{`(?m)x$`, true},
		{`\Ax`, true},
		{`x\z`, true},
		{`x.`, true},
		{`(?s)x.`, true},
		{`a\]`, true},
		{`(x|[\]y])`, true},
		{`[\]-a]`, true},
		{`[A-\]]`, true},
	} {
		if got := readsMarkers(valueRule{re: regexp.MustCompile(tt.pattern)}); got != tt.want {
			t.Errorf("readsMarkers(%q) = %v, want %v", tt.pattern, got, tt.want)
		}
	}
	if !readsMarkers(valueRule{re: regexp.MustCompile(`x`), find: func(string, int, int) ([][2]int, int) { return nil, 0 }}) {
		t.Error("readsMarkers of a pattern with a finder = false, want true")
	}
}

func TestFollowerOnlyForPatternsReadingAWordBoundary(t *testing.T) {
	for _, tt := range []struct {
		pattern string
		want    bool
	}{
		{`\b[xyz]`, true},
		{`\d{4}\B`, true},
		{`\d{4}`, false},
		{`^\bx`, false},
		{`\bx$`, false},
		{`\b.`, false},
		{`\b[a\[]`, false},
		{`\bx\]`, false},
		{`\b[^a]`, false},
		{`\bx"`, false},
	} {
		if got := follower(valueRule{re: regexp.MustCompile(tt.pattern)}) != nil; got != tt.want {
			t.Errorf("follower(%q) != nil = %v, want %v", tt.pattern, got, tt.want)
		}
	}
	if follower(valueRule{re: regexp.MustCompile(`\bx`), find: func(string, int, int) ([][2]int, int) { return nil, 0 }}) != nil {
		t.Error("follower of a pattern with a finder != nil, want nil")
	}
}

func TestNonEmptyDropsEmptyAndDuplicates(t *testing.T) {
	got := nonEmpty([]string{"b", "", "a", "b", "", "a"})
	if len(got) != 2 || !slices.Contains(got, "a") || !slices.Contains(got, "b") {
		t.Errorf("nonEmpty = %q, want a and b once each", got)
	}
}

// TestRedactorPrefixExtendingAnother pins that a prefix that extends another is matched whole,
// whatever order the prefixes are given in: the run after the shorter prefix would otherwise keep
// the rest of the longer one in front of "[REDACTED]".
func TestRedactorPrefixExtendingAnother(t *testing.T) {
	for _, prefixes := range [][]string{{"ab_", "ab_long_"}, {"ab_long_", "ab_"}} {
		r := New(NewRedaction().HTTP().Prefixes(prefixes...))
		for in, want := range map[string]string{
			"x ab_long_XYZ y": "x ab_long_[REDACTED] y",
			"x ab_XYZ y":      "x ab_[REDACTED] y",
		} {
			if got := r.lineAs(in, shapeText); got != want {
				t.Errorf("prefixes %q: line(%q) = %q, want %q", prefixes, in, got, want)
			}
		}
	}
}

// TestRedactorAuthSchemeInAnyCase pins that the prefixes of HTTP, its authentication schemes,
// match in any letter case and keep the scheme as written, while a tool prefix matches only as
// given.
func TestRedactorAuthSchemeInAnyCase(t *testing.T) {
	r := New(NewRedaction().HTTP().Prefixes("ghp_"))
	for in, want := range map[string]string{
		"Bearer x":                 "Bearer [REDACTED:credential]",
		"bearer x":                 "bearer [REDACTED:credential]",
		"BEARER x":                 "BEARER [REDACTED:credential]",
		"bEaReR tok":               "bEaReR [REDACTED:credential]",
		"Basic x":                  "Basic [REDACTED:credential]",
		"basic x":                  "basic [REDACTED:credential]",
		"BASIC x":                  "BASIC [REDACTED:credential]",
		`{"auth":"bearer abc123"}`: `{"auth":"bearer [REDACTED:credential]"}`,
		"ghp_x":                    "ghp_[REDACTED]",
		"GHP_x":                    "GHP_x",
		"Ghp_x":                    "Ghp_x",
		"bearer":                   "bearer",
		"bearer  x":                "bearer  x",
	} {
		got := r.line(in)
		if got != want {
			t.Errorf("line(%q) = %q, want %q", in, got, want)
		}
		if again := r.line(got); again != got {
			t.Errorf("line(%q) = %q, not idempotent on %q", got, again, in)
		}
	}
}

// TestRedactorToolPrefixExtendingAScheme pins that a tool prefix that extends an HTTP scheme and
// is added before it matches as given, while the scheme alone still matches in any letter case,
// and that the scheme added first claims the token of both.
func TestRedactorToolPrefixExtendingAScheme(t *testing.T) {
	if got, want := New(NewRedaction().HTTP().Prefixes("Basic ab_")).lineAs("x Basic ab_XYZ y", shapeText),
		"x Basic [REDACTED:credential] y"; got != want {
		t.Errorf("HTTP first: line = %q, want %q", got, want)
	}
	r := New(NewRedaction().Prefixes("Basic ab_").HTTP())
	for in, want := range map[string]string{
		"x Basic ab_XYZ y": "x Basic ab_[REDACTED] y",
		"x basic ab_XYZ y": "x basic [REDACTED:credential] y",
		"x BASIC XYZ y":    "x BASIC [REDACTED:credential] y",
	} {
		if got := r.lineAs(in, shapeText); got != want {
			t.Errorf("line(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRedactorZeroRedactionRedactsNothing(t *testing.T) {
	r := New(NewRedaction())
	for _, in := range []string{
		"Authorization: x",
		"Cookie: x",
		"Bearer abc",
		"Basic abc",
		"ssn: 123-45-6789",
		"card 4111 1111 1111 1111",
		"mail alice@example.com",
		`{"Authorization":"x","n":1}`,
		`{"Cookie":[1,2]}`,
		"any: value",
		"plain text",
	} {
		if got := r.line(in); got != in {
			t.Errorf("line(%q) = %q, want it unchanged", in, got)
		}
	}
	if _, ok := r.KeyMarker("Authorization"); ok {
		t.Error("KeyMarker(Authorization) reports a key, want none")
	}
}

func TestRedactorHTTPRedactsTheCredentials(t *testing.T) {
	r := New(NewRedaction().HTTP())
	for in, want := range map[string]string{
		"Authorization: x":       "Authorization: [REDACTED:credential]",
		"Proxy-Authorization: x": "Proxy-Authorization: [REDACTED:credential]",
		"Cookie: x":              "Cookie: [REDACTED:credential]",
		"Set-Cookie: x":          "Set-Cookie: [REDACTED:credential]",
		"Bearer abc":             "Bearer [REDACTED:credential]",
		"Basic abc":              "Basic [REDACTED:credential]",
	} {
		if got := r.lineAs(in, shapeText); got != want {
			t.Errorf("line(%q) = %q, want %q", in, got, want)
		}
	}
	for _, key := range []string{"authorization", "Proxy-Authorization", "COOKIE", "set-cookie", "set_cookie", "setCookie"} {
		if mk, ok := r.KeyMarker(key); !ok || mk != "[REDACTED:credential]" {
			t.Errorf("KeyMarker(%q) = %q, %v, want [REDACTED:credential], true", key, mk, ok)
		}
	}
}

func TestRedactorLineByShape(t *testing.T) {
	r := New(NewRedaction().HTTP().Prefixes("ghp_").Keys("X-Api-Key"))
	tests := []struct {
		name, in, want string
	}{
		{"plain quoted cookie", `Set-Cookie: sid="abc123"; Path=/`, "Set-Cookie: [REDACTED:credential]"},
		{"json cookie key", `{"Cookie":"sid=abc"}`, `{"Cookie":"[REDACTED:credential]"}`},
		{"json tool header key", `{"X-Api-Key":"k1","n":1}`, `{"X-Api-Key":"[REDACTED]","n":1}`},
		{"json with spaces", `  {"x-api-key" : "k1"} `, `  {"x-api-key" : "[REDACTED]"} `},
		{"json header in a string", `{"msg":"Cookie: a=\"b\" c","n":1}`, `{"msg":"Cookie: [REDACTED:credential]","n":1}`},
		{"invalid json is text", `{"Cookie":"cut`, `{"Cookie":[REDACTED:credential]`},
		{"quoted key in text", `plain "X-Api-Key":"k2" tail`, `plain "X-Api-Key":[REDACTED]`},
		{"json array", `[{"Cookie":"a"}]`, `[{"Cookie":"[REDACTED:credential]"}]`},
		{"bracketed text", `[INFO] Cookie: a="b" c`, `[INFO] Cookie: [REDACTED:credential]`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := r.line(tt.in)
			if got != tt.want {
				t.Errorf("line(%q) = %q, want %q", tt.in, got, tt.want)
			}
			if again := r.line(got); again != got {
				t.Errorf("line(%q) = %q, want it unchanged", got, again)
			}
			if json.Valid([]byte(tt.in)) && !json.Valid([]byte(got)) {
				t.Errorf("line(%q) = %q, not valid JSON", tt.in, got)
			}
		})
	}
}

// TestRedactorIndentedJSONValue pins that the value of a redacted key that is an array or an object
// spanning several lines of an indented document is replaced whole, up to its closing bracket.
func TestRedactorIndentedJSONValue(t *testing.T) {
	r := New(NewRedaction().HTTP())
	in := "{\n  \"Cookie\": [\n    \"sid=secret1\",\n    \"tok=secret2\"\n  ],\n  \"Set-Cookie\": {\n    \"a\": \"secret3\"\n  },\n  \"n\": 1\n}\n"
	want := "{\n  \"Cookie\": \"[REDACTED:credential]\",\n  \"Set-Cookie\": \"[REDACTED:credential]\",\n  \"n\": 1\n}\n"
	for name, redact := range map[string]func(string) string{"JSON": r.JSON, "Text": r.Text} {
		got := redact(in)
		if got != want {
			t.Errorf("%s(%q) = %q, want %q", name, in, got, want)
		}
		if !json.Valid([]byte(got)) {
			t.Errorf("%s(%q) = %q, not valid JSON", name, in, got)
		}
		if strings.Contains(got, "secret") {
			t.Errorf("%s(%q) = %q, holds a secret", name, in, got)
		}
	}
}

// TestRedactorDecodeBytes pins that a JSON string that is the base64 form of bytes holding a
// secret becomes those bytes, redacted, as a JSON string, wherever it sits, while every other
// string, including base64 of clean bytes and base64 that follows an escaped quote inside a
// string, is left as it is.
func TestRedactorDecodeBytes(t *testing.T) {
	r := New(NewRedaction().HTTP())
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	secret := b64("Authorization: Bearer tok")
	tests := []struct {
		name, in, want string
	}{
		{"whole value", `"` + secret + `"`, `"Authorization: [REDACTED:credential]"`},
		{"among clean strings", `["` + b64("safe") + `","` + secret + `","` + b64("x") + `"]`,
			`["` + b64("safe") + `","Authorization: [REDACTED:credential]","` + b64("x") + `"]`},
		{"in an object", `{"Body":"` + secret + `","n":1}`, `{"Body":"Authorization: [REDACTED:credential]","n":1}`},
		{"padding cut", `"` + strings.TrimSuffix(secret, "=") + `"`, `"Authorization: [REDACTED:credential]"`},
		{"quote in the bytes", `"` + b64("say \"hi\" <&> Bearer tok") + `"`, `"say \"hi\" <&> Bearer [REDACTED:credential]"`},
		{"clean bytes", `"` + b64("raw bytes") + `"`, `"` + b64("raw bytes") + `"`},
		{"after an escaped quote", `{"m":"x \"` + secret + `"}`, `{"m":"x \"` + secret + `"}`},
		{"after an escaped backslash", `{"a":"\\","b":"` + secret + `"}`, `{"a":"\\","b":"Authorization: [REDACTED:credential]"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := r.DecodeBytes(tt.in)
			if got != tt.want {
				t.Errorf("decodeBytes(%q) = %q, want %q", tt.in, got, tt.want)
			}
			if !json.Valid([]byte(got)) {
				t.Errorf("decodeBytes(%q) = %q, not valid JSON", tt.in, got)
			}
		})
	}
}

// BenchmarkContentSpans redacts a 64 KiB line of back-to-back matches of one Rule, or of a Rule
// beside every match of the Rule before it, rewritten or not; the time grows linearly with the line.
func BenchmarkContentSpans(b *testing.B) {
	for name, tc := range map[string]struct {
		red  Redaction
		unit string
	}{
		"pattern": {NewRedaction().Pattern("n", regexp.MustCompile(`\d{4}`), nil), "1234 "},
		"prefix":  {NewRedaction().Prefixes("tok_"), "tok_abcd "},
		"pattern after a pattern": {NewRedaction().Pattern("a", regexp.MustCompile(`x`), nil).
			Pattern("n", regexp.MustCompile(`\d{4}`), nil), "x1234 "},
		"rewrite beside another Rule": {NewRedaction().Add(NewRule(Prefix("ghp_"), Mask("gh"))).
			Add(NewRule(Prefix("tok_"), Marker("tok"))), "ghp_abcd tok_abcd "},
	} {
		for _, size := range []int{64 << 10, 128 << 10} {
			line := strings.Repeat(tc.unit, size/len(tc.unit))
			r := New(tc.red)
			b.Run(fmt.Sprintf("%s/%dKiB", name, size>>10), func(b *testing.B) {
				for range b.N {
					r.Text(line)
				}
			})
		}
	}
}

func TestRewritingStrategiesRewriteWhatTheyClaim(t *testing.T) {
	r := New(NewRedaction().
		Add(NewRule(Name("password"), Partial("pw"))).
		Add(NewRule(Prefix("ghp_"), Partial("gh"))).
		Add(NewRule(Pattern(regexp.MustCompile(`\b[a-z]+@[a-z]+\.com\b`), nil), Mask("email"))))
	tests := []struct{ name, in, want string }{
		{"text key", "password: abcdefghij", "password: ab*******j"},
		{"prefix token", "token ghp_abcdefghij end", "token ghp_ab*******j end"},
		{"pattern", "to alice@example.com now", "to ***************** now"},
		{"json string key", `{"password":"abcdefghij"}`, `{"password":"ab*******j"}`},
		{"json escaped key value", `{"password":"a\"bcdefghij"}`, `{"password":"a\"********j"}`},
		{"json number key", `{"password":1234567890}`, `{"password":"12*******0"}`},
		{"json array key", `{"password":["abcdefghij",1234]}`, `{"password":["ab*******j","1***"]}`},
		{"json object key", `{"password":{"a":"abcdefghij"}}`, `{"password":"[REDACTED:pw]"}`},
		{"json array element object", `{"password":[{"a":1}]}`, `{"password":["[REDACTED:pw]"]}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := r.Text(tt.in); got != tt.want {
				t.Errorf("Text(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestRewrittenTextIsStableUnderASecondPass(t *testing.T) {
	digits := regexp.MustCompile(`\d+`)
	for _, st := range []struct {
		name string
		s    func(string) Strategy
	}{{"mask", Mask}, {"partial", Partial}} {
		// alone builds the Redactor from the row's finder only; a second prefix Rule for the same
		// prefix would overlap every token and turn each rewrite into the marker.
		for _, f := range []struct {
			name   string
			finder Finder
			alone  bool
			in     string
		}{
			{"prefix", Prefix("ghp_"), true, "a ghp_abcdefghij b ghp_ab*******j c ghp_x*y"},
			{"pattern", Pattern(digits, nil), false, "a 1234567890 b"},
			{"pattern in json", Pattern(digits, nil), false, `{"msg":"a 1234567890 b","n":1234567890}`},
			{"pattern beside a token", Pattern(digits, nil), false, "ghp_12345678 9876543210"},
		} {
			t.Run(st.name+"/"+f.name, func(t *testing.T) {
				red := NewRedaction()
				if !f.alone {
					red = red.Add(NewRule(Prefix("ghp_"), st.s("gh")))
				}
				r := New(red.Add(NewRule(f.finder, st.s("t"))))
				once := r.Text(f.in)
				if once == f.in {
					t.Fatalf("Text(%q) replaced nothing", f.in)
				}
				if twice := r.Text(once); twice != once {
					t.Errorf("Text(Text(%q)) = %q, want %q", f.in, twice, once)
				}
			})
		}
	}
}

// A rewriting prefix Rule reads "*" as a token character, so a token already starred, in part or
// whole, is rewritten under its Strategy like any other token, and the rewrite is read again as
// itself.
func TestStarredPrefixTokenIsRewrittenAndStableUnderASecondPass(t *testing.T) {
	tests := []struct {
		name string
		st   Strategy
		in   string
		want string
	}{
		{"mask plain", Mask("t"), "ghp_abcdefghij", "ghp_**********"},
		{"mask starred", Mask("t"), "ghp_ab*******j", "ghp_**********"},
		{"mask short starred", Mask("t"), "ghp_x*y", "ghp_***"},
		{"partial plain", Partial("t"), "ghp_abcdefghij", "ghp_ab*******j"},
		{"partial starred", Partial("t"), "ghp_ab*******j", "ghp_ab*******j"},
		{"partial short starred", Partial("t"), "ghp_x*y", "ghp_***"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := New(NewRedaction().Add(NewRule(Prefix("ghp_"), tt.st)))
			once := r.Text(tt.in)
			if once != tt.want {
				t.Fatalf("Text(%q) = %q, want %q", tt.in, once, tt.want)
			}
			if twice := r.Text(once); twice != once {
				t.Errorf("Text(%q) = %q, want it unchanged", once, twice)
			}
		})
	}
}

func TestPartialPatternWhoseOutputMatchesAgainFallsBackToTheMarker(t *testing.T) {
	r := New(NewRedaction().Add(NewRule(Pattern(regexp.MustCompile(`\d+`), nil), Partial("n"))))
	// The digits Partial keeps match \d+ again, so the line is written with the marker.
	if got, want := r.Text("id 1234567890 x"), "id [REDACTED:n] x"; got != want {
		t.Errorf("Text = %q, want %q", got, want)
	}
	m := New(NewRedaction().Add(NewRule(Pattern(regexp.MustCompile(`\d+`), nil), Mask("n"))))
	if got, want := m.Text("id 1234567890 x"), "id ********** x"; got != want {
		t.Errorf("Text = %q, want %q", got, want)
	}
}

func TestPrefixTokenRewrittenKeepsItsRunesUnderASecondPass(t *testing.T) {
	r := New(NewRedaction().Add(NewRule(Prefix("ghp_"), Partial("gh"))))
	const once = "x ghp_ab*******j y"
	if got := r.Text("x ghp_abcdefghij y"); got != once {
		t.Fatalf("Text = %q, want %q", got, once)
	}
	if got := r.Text(once); got != once {
		t.Errorf("Text(%q) = %q, want it unchanged", once, got)
	}
}

// A rewriting prefix Rule reads its token across "*", so two tokens joined by one are one match of
// it; rewritten whole, the runes kept at its end would be the whole second token. Such a match takes
// the marker, while the Rule's own output, which holds no prefix after its stars, is rewritten.
func TestStarredPrefixMatchHoldingASecondTokenTakesTheMarker(t *testing.T) {
	r := New(NewRedaction().Add(NewRule(Prefix("ghp_"), Partial("gh"))))
	for _, in := range []string{
		"x ghp_" + strings.Repeat("a", 80) + "*ghp_abcdef y",
		"x ghp_*****ghp_abcdef y",
	} {
		const want = "x ghp_[REDACTED:gh] y"
		if got := r.Text(in); got != want {
			t.Errorf("Text(%.40q) = %q, want %q", in, got, want)
		}
		if got := r.Text(want); got != want {
			t.Errorf("Text(%q) = %q, want it unchanged", want, got)
		}
	}
	const once = "x ghp_ab*******j y"
	if got := r.Text(once); got != once {
		t.Errorf("Text(%q) = %q, want it unchanged", once, got)
	}
}

// A partial Rule keeps runes at the ends of its match, and a secret another Rule matches inside or
// across that match ends where the match does: none of its runes is written, whichever Rule comes
// first and whatever the inner Rule's Strategy.
func TestRewrittenMatchKeepsNoRuneOfAnotherRulesMatch(t *testing.T) {
	// The token is built from its bytes, so the fixture does not read as a credential in the source.
	opaque := fmt.Sprintf("%x", []byte{0x01, 0x23, 0x45, 0x67, 0x89, 0xab, 0xcd, 0xef})
	line := "GET https://api.example.com/x?token=" + opaque
	url := NewRule(Pattern(regexp.MustCompile(`https?://\S+`), nil), Partial("url"))
	for _, inner := range []struct {
		name string
		st   Strategy
	}{{"marker", Marker("tok")}, {"mask", Mask("tok")}, {"partial", Partial("tok")}} {
		tok := NewRule(Pattern(regexp.MustCompile(`token=\S+`), nil), inner.st)
		for name, red := range map[string]Redaction{
			"url first":   NewRedaction().Add(url).Add(tok),
			"token first": NewRedaction().Add(tok).Add(url),
		} {
			t.Run(inner.name+"/"+name, func(t *testing.T) {
				r := New(red)
				var out strings.Builder
				w := NewWriter(&out, r)
				if _, err := w.Write([]byte(line + "\n")); err != nil {
					t.Fatal(err)
				}
				if err := w.Close(); err != nil {
					t.Fatal(err)
				}
				for path, got := range map[string]string{"Text": r.Text(line), "Writer": out.String()} {
					for i := 0; i+3 <= len(opaque); i++ {
						if sub := opaque[i : i+3]; strings.Contains(got, sub) {
							t.Errorf("%s = %q, holds %q of the token", path, got, sub)
							break
						}
					}
				}
			})
		}
	}
	r := New(NewRedaction().Add(url).Add(NewRule(Pattern(regexp.MustCompile(`token=\S+`), nil), Marker("tok"))))
	if got, want := r.Text(line), "GET [REDACTED:url]"; got != want {
		t.Errorf("Text(%q) = %q, want %q", line, got, want)
	}
	apart := "GET https://api.example.com/x token=" + opaque
	if got, want := r.Text(apart), "GET http******************m/x [REDACTED:tok]"; got != want {
		t.Errorf("Text(%q) = %q, want %q", apart, got, want)
	}
}

// A rewritten match that only touches another Rule's match, before or after it, keeps its rewrite:
// none of its kept runes is the other match's.
func TestRewrittenMatchTouchingAnotherRulesMatchIsRewritten(t *testing.T) {
	r := New(NewRedaction().
		Add(NewRule(Pattern(regexp.MustCompile(`foo`), nil), Marker("a"))).
		Add(NewRule(Pattern(regexp.MustCompile(`bar`), nil), Mask("b"))))
	for in, want := range map[string]string{"foobar": "[REDACTED:a]***", "barfoo": "***[REDACTED:a]"} {
		if got := r.Text(in); got != want {
			t.Errorf("Text(%q) = %q, want %q", in, got, want)
		}
	}
}

// A key value that a content Rule's match only touches, ending where the value starts, is rewritten
// by its key's Strategy.
func TestKeyValueTouchingAContentMatchIsRewritten(t *testing.T) {
	r := New(NewRedaction().
		Add(NewRule(Name("password"), Mask("pw"))).
		Add(NewRule(Pattern(regexp.MustCompile(`rd: `), nil), Marker("c"))))
	if got, want := r.Text("password: abcdef"), "passwo[REDACTED:c]******"; got != want {
		t.Errorf("Text = %q, want %q", got, want)
	}
}

func TestKeyTextAndKeyJSONApplyTheKeyStrategy(t *testing.T) {
	r := New(NewRedaction().Add(NewRule(Name("password"), Mask("pw"))).Keys("token"))
	if got, ok := r.KeyText("Password", "secret"); !ok || got != "******" {
		t.Errorf("KeyText(Password) = %q, %v, want ******, true", got, ok)
	}
	if got, ok := r.KeyText("token", "secret"); !ok || got != "[REDACTED]" {
		t.Errorf("KeyText(token) = %q, %v, want [REDACTED], true", got, ok)
	}
	if got, ok := r.KeyJSON("password", `[12,{"a":1}]`); !ok || got != `["**","[REDACTED:pw]"]` {
		t.Errorf("KeyJSON(password) = %q, %v", got, ok)
	}
	if _, ok := r.KeyText("other", "x"); ok {
		t.Error("KeyText(other) reports a key, want none")
	}
}

// KeyRewrites reports a key whose Strategy rewrites text, and neither a marker key nor a key r does
// not redact.
func TestKeyRewritesReportsAKeyWhoseStrategyRewritesText(t *testing.T) {
	r := New(NewRedaction().Add(NewRule(Name("password"), Mask("pw"))).Keys("token"))
	for key, want := range map[string]bool{"Password": true, "token": false, "other": false} {
		if got := r.KeyRewrites(key); got != want {
			t.Errorf("KeyRewrites(%q) = %v, want %v", key, got, want)
		}
	}
}

// KeyJSON writes a marker key's marker in place of any value, the marker of a rewriting key in place
// of text that is not one JSON value, and a rewritten string with no HTML escape, as the slog JSON
// handler writes a string.
func TestKeyJSONEdges(t *testing.T) {
	r := New(NewRedaction().Add(NewRule(Name("password"), Partial("pw"))).Keys("token"))
	for _, tt := range []struct{ key, raw, want string }{
		{"token", `{"a":1}`, `"[REDACTED]"`},
		{"password", `1 2`, `"[REDACTED:pw]"`},
		{"password", `{`, `"[REDACTED:pw]"`},
		{"password", `"<<<<<<<<<<"`, `"<<*******<"`},
	} {
		if got, _ := r.KeyJSON(tt.key, tt.raw); got != tt.want {
			t.Errorf("KeyJSON(%s, %s) = %s, want %s", tt.key, tt.raw, got, tt.want)
		}
	}
}

func TestKeyValueWhoseKeptRunesAContentRuleClaimsTakesTheMarker(t *testing.T) {
	r := New(NewRedaction().
		Add(NewRule(Name("authorization"), Partial("secret"))).
		Add(NewRule(Prefix("ghp_"), Marker("gh"))))
	token := "ghp_" + strings.Repeat("a1B2c3", 6)
	if got, ok := r.KeyText("authorization", token); !ok || got != "[REDACTED:secret]" {
		t.Errorf("KeyText(token) = %q, %v, want [REDACTED:secret], true", got, ok)
	}
	if got, _ := r.KeyText("authorization", "abcdefghij"); got != "ab*******j" {
		t.Errorf("KeyText(abcdefghij) = %q, want ab*******j", got)
	}
	if got, _ := r.KeyJSON("authorization", `"`+token+`"`); got != `"[REDACTED:secret]"` {
		t.Errorf("KeyJSON(token) = %s, want \"[REDACTED:secret]\"", got)
	}
	const want = `["ab*******j",["[REDACTED:secret]"]]`
	if got, _ := r.KeyJSON("authorization", `["abcdefghij",["`+token+`"]]`); got != want {
		t.Errorf("KeyJSON(array) = %s, want %s", got, want)
	}
}

func TestKeyValueEndingInATokenTakesTheMarker(t *testing.T) {
	r := New(NewRedaction().
		Add(NewRule(Name("authorization"), Partial("secret"))).
		Add(NewRule(Prefix("ghp_"), Marker("gh"))))
	tail := strings.Repeat("a1B2c3", 6)
	value := strings.Repeat("a", 60) + " ghp_" + tail
	if got, ok := r.KeyText("authorization", value); !ok || got != "[REDACTED:secret]" {
		t.Errorf("KeyText = %q, %v, want [REDACTED:secret], true", got, ok)
	}
	for name, got := range map[string]string{
		"KeyJSON string": func() string { s, _ := r.KeyJSON("authorization", `"`+value+`"`); return s }(),
		"KeyJSON array":  func() string { s, _ := r.KeyJSON("authorization", `["`+value+`"]`); return s }(),
		"line string":    r.Text(`{"authorization":"` + value + `"}`),
		"line array":     r.Text(`{"authorization":["` + value + `"]}`),
		"line escaped":   r.Text(`{"authoriz\u0061tion":"` + value + `"}`),
	} {
		if strings.Contains(got, tail[len(tail)-6:]) || !strings.Contains(got, "[REDACTED:secret]") {
			t.Errorf("%s = %s, want the marker in place of the value", name, got)
		}
	}
	plain := strings.Repeat("a", 60) + " " + tail
	if got, _ := r.KeyText("authorization", plain); got != partial(plain) {
		t.Errorf("KeyText(plain) = %q, want %q", got, partial(plain))
	}
	if got, want := r.Text(`{"authorization":"`+plain+`"}`), `{"authorization":"`+partial(plain)+`"}`; got != want {
		t.Errorf("Text(plain) = %s, want %s", got, want)
	}
}

func TestPartialHeaderValueSpanningMoreThanTheSecretTakesTheMarker(t *testing.T) {
	r := New(NewRedaction().Add(NewRule(Name("password"), Partial("pw"))))
	line := "password: hunter2 user=alice path=/api/v1/things status=200 duration=12ms"
	for name, in := range map[string]string{
		"text":      line,
		"json":      `{"msg":"` + line + `"}`,
		"json bare": `{"msg":"x password: hunter2 user=alice"}`,
	} {
		t.Run(name, func(t *testing.T) {
			got := r.Text(in)
			for i := 1; i <= len("hunter2"); i++ {
				if strings.Contains(got, "hunter2"[:i]) {
					t.Errorf("Text(%q) = %q, holds %q", in, got, "hunter2"[:i])
				}
			}
			if !strings.Contains(got, "[REDACTED:pw]") {
				t.Errorf("Text(%q) = %q, want the marker", in, got)
			}
		})
	}
	if got, want := r.Text(`{"password":"hunter2xyz","a":"b"}`), `{"password":"hu*******z","a":"b"}`; got != want {
		t.Errorf("Text = %q, want %q", got, want)
	}
}

// A text header's value and a JSON bare-colon value are rewritten only when the whole value is
// one token, and the output is redacted again to itself, through Text and through a Writer.
func TestPartialHeaderValueOfOneTokenIsRewritten(t *testing.T) {
	r := New(NewRedaction().
		Add(NewRule(Name("password"), Partial("pw"))).
		Add(NewRule(Name("authorization"), Partial("auth"))).
		Add(NewRule(Prefix("ghp_"), Marker("gh"))))
	tests := []struct{ name, in, want string }{
		{"text token", "password: abcdefghij", "password: ab*******j"},
		{"text token and trailing space", "password: abcdefghij \t", "password: ab*******j \t"},
		{"text token after a field", "user=alice password: abcdefghij", "user=alice password: ab*******j"},
		{"json bare token", `{"msg":"x password: abcdefghij"}`, `{"msg":"x password: ab*******j"}`},
		{"bearer", "Authorization: Bearer abc123def", "Authorization: [REDACTED:auth]"},
		{"token and punctuation", "password: abc;rest-of-line", "password: [REDACTED:pw]"},
		{"json bare bearer", `{"msg":"Authorization: Bearer abc123def"}`, `{"msg":"Authorization: [REDACTED:auth]"}`},
		{"token ending in a prefix token", "password: abcdef.ghp_" + strings.Repeat("a1B2c3", 6), "password: [REDACTED:pw]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			once := r.Text(tt.in)
			if once != tt.want {
				t.Fatalf("Text(%q) = %q, want %q", tt.in, once, tt.want)
			}
			if twice := r.Text(once); twice != once {
				t.Errorf("Text(%q) = %q, want it unchanged", once, twice)
			}
			for _, in := range []string{tt.in, once} {
				var out strings.Builder
				w := NewWriter(&out, r)
				if _, err := w.Write([]byte(in + "\n")); err != nil {
					t.Fatal(err)
				}
				if err := w.Close(); err != nil {
					t.Fatal(err)
				}
				if got := out.String(); got != tt.want+"\n" {
					t.Errorf("Writer(%q) = %q, want %q", in, got, tt.want+"\n")
				}
			}
		})
	}
}

// A rewritten match whose text is already in its Strategy's output shape is unchanged, and it still
// holds the bytes a later Rule's match needed: it takes its marker, so none of those bytes is
// written.
func TestUnchangedRewriteAnotherRuleOverlapsTakesTheMarker(t *testing.T) {
	gh := NewRule(Prefix("ghp_"), Partial("gh"))
	tests := []struct {
		name, in, want string
		red            Redaction
	}{
		{
			"suffix the later Rule matches",
			"x ghp_public" + strings.Repeat("*", 28) + "secret y", "x ghp_[REDACTED:gh] y",
			NewRedaction().Add(gh).Add(NewRule(Pattern(regexp.MustCompile(`secret\b`), nil), Marker("s"))),
		},
		{
			"starred suffix the later Rule matches",
			"x ghp_AB*******Z y", "x ghp_[REDACTED:gh] y",
			NewRedaction().Add(gh).Add(NewRule(Pattern(regexp.MustCompile(`AB\*{7}Z`), nil), Marker("s"))),
		},
		{
			"no other Rule's match",
			"x ghp_AB*******Z y", "x ghp_AB*******Z y",
			NewRedaction().Add(gh).Add(NewRule(Pattern(regexp.MustCompile(`secret\b`), nil), Marker("s"))),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := New(tt.red)
			once := r.Text(tt.in)
			if once != tt.want {
				t.Fatalf("Text(%q) = %q, want %q", tt.in, once, tt.want)
			}
			if twice := r.Text(once); twice != once {
				t.Errorf("Text(%q) = %q, want it unchanged", once, twice)
			}
		})
	}
}

// A line of many matches of several Rules, some overlapping, redacts each as it is redacted alone.
func TestManyRewrittenMatchesBesideOtherRulesMatches(t *testing.T) {
	r := New(NewRedaction().
		Add(NewRule(Pattern(regexp.MustCompile(`https?://\S+`), nil), Partial("url"))).
		Add(NewRule(Prefix("ghp_"), Mask("gh"))).
		Add(NewRule(Pattern(regexp.MustCompile(`token=\S+`), nil), Marker("tok"))))
	units := []string{"https://a.example.com/x?token=0123456789", "ghp_abcdefghij", "token=abcdef",
		"https://b.example.com/y", "ghp_ab*******j"}
	var in, want []string
	for i := range 10000 {
		u := units[i%len(units)]
		in = append(in, u)
		want = append(want, r.Text(u))
	}
	if got := r.Text(strings.Join(in, " ")); got != strings.Join(want, " ") {
		t.Errorf("Text of %d matches differs from each match redacted alone", len(in))
	}
}

// A content Rule that needs the text around a key value, such as the key before it, reads the line
// before the value is rewritten: a value its match overlaps takes the key's marker, so none of the
// runes a partial Strategy keeps is written, through Text and through a Writer.
func TestRewrittenKeyValueAContentRuleOverlapsTakesTheMarker(t *testing.T) {
	keyed := func(pattern string) *Redactor {
		return New(NewRedaction().
			Add(NewRule(Name("password"), Partial("pw"))).
			Add(NewRule(Pattern(regexp.MustCompile(pattern), nil), Marker("line"))))
	}
	tests := []struct {
		name, in, want string
		r              *Redactor
	}{
		{"text header", "password: abcdefghij", "password: [REDACTED:pw]", keyed(`^password: [A-Za-z]{10}$`)},
		{"json bare header", `{"msg":"x password: abcdefghij"}`, `{"msg":"x password: [REDACTED:pw]"}`, keyed(`password: [a-z]{10}`)},
		{"no overlapping match", "password: abcdefghij", "password: ab*******j", keyed(`^user: [A-Za-z]{10}$`)},
		{"match beside the value", "x=1 password: abcdefghij", "[REDACTED:line] password: ab*******j", keyed(`x=1`)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			once := tt.r.Text(tt.in)
			if once != tt.want {
				t.Fatalf("Text(%q) = %q, want %q", tt.in, once, tt.want)
			}
			if twice := tt.r.Text(once); twice != once {
				t.Errorf("Text(%q) = %q, want it unchanged", once, twice)
			}
			var out strings.Builder
			w := NewWriter(&out, tt.r)
			if _, err := w.Write([]byte(tt.in + "\n")); err != nil {
				t.Fatal(err)
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			if got := out.String(); got != tt.want+"\n" {
				t.Errorf("Writer(%q) = %q, want %q", tt.in, got, tt.want+"\n")
			}
		})
	}
}

// Name replaces a secret in an attribute or group name as a JSON property name has it replaced: by
// its Rule's marker under every Strategy, so the name never becomes another rewritten name.
func TestRedactorNameRedactsAsAJSONPropertyName(t *testing.T) {
	r := New(NewRedaction().
		Add(NewRule(Prefix("ghp_"), Partial("gh"))).
		Add(NewRule(Pattern(regexp.MustCompile(`abcdefghij`), nil), Mask("field"))).
		Add(NewRule(Name("password"), Partial("pw"))))
	tests := []struct{ in, want string }{
		{"ghp_abcdefghij", "ghp_[REDACTED:gh]"},
		{"x.abcdefghij", "x.[REDACTED:field]"},
		{"password", "password"},
		{"status", "status"},
		{`odd "name"` + "\n", `odd "name"` + "\n"},
		{"", ""},
	}
	for _, tt := range tests {
		if got := r.Name(tt.in); got != tt.want {
			t.Errorf("Name(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
	if got := New(NewRedaction()).Name("ghp_abcdefghij"); got != "ghp_abcdefghij" {
		t.Errorf("Name with no rule = %q, want it unchanged", got)
	}
}

// Two distinct property names one Rule claims share its marker, under a rewriting Strategy as under
// Marker, and the line stays valid JSON.
func TestTwoNamesOneRuleClaimsShareItsMarker(t *testing.T) {
	pattern := Pattern(regexp.MustCompile(`abcdefghij|klmnopqrst`), nil)
	for _, st := range []Strategy{Marker("field"), Mask("field"), Partial("field")} {
		r := New(NewRedaction().Add(NewRule(pattern, st)))
		got := r.Text(`{"abcdefghij":1,"klmnopqrst":2}`)
		if want := `{"[REDACTED:field]":1,"[REDACTED:field]":2}`; got != want {
			t.Errorf("Text = %q, want %q", got, want)
		}
		if !json.Valid([]byte(got)) {
			t.Errorf("Text = %q, not valid JSON", got)
		}
	}
}

// A key whose Strategy writes its marker, here for a boolean and an object, takes the marker
// whatever another Rule rewrites, and no content scan is run to decide it.
func TestMarkerKeyValueIsTheMarkerBesideARewritingRule(t *testing.T) {
	r := New(NewRedaction().
		Add(NewRule(Name("secret"), Marker("s"))).
		Add(NewRule(Prefix("ghp_"), Mask("gh"))))
	in := `{"secret":true,"o":{"secret":{"a":1}}}`
	values := r.headerValues(in)
	if len(values) != 2 {
		t.Fatalf("headerValues = %+v, want 2", values)
	}
	for _, v := range values {
		if v.rewrites(in) {
			t.Errorf("value at %d is rewritten, want the marker", v.value)
		}
	}
	calls := 0
	got := r.jsonValuesChecked(in, modeRewrite, func(int, int) bool { calls++; return false })
	if want := `{"secret":"[REDACTED:s]","o":{"secret":"[REDACTED:s]"}}`; got != want {
		t.Errorf("jsonValuesChecked = %q, want %q", got, want)
	}
	if calls != 0 {
		t.Errorf("hit was asked %d times, want 0", calls)
	}
	if got, want := r.JSON(in), `{"secret":"[REDACTED:s]","o":{"secret":"[REDACTED:s]"}}`; got != want {
		t.Errorf("JSON = %q, want %q", got, want)
	}
}

// A secret JSON quoting hides from a Rule, a tab in a prefix or a line break before a \b, is found
// in the name as it is, and the name fails closed to the marker with no part of the secret.
func TestRedactorNameFindsASecretQuotingHides(t *testing.T) {
	tests := []struct {
		r      *Redactor
		in     string
		secret string
	}{
		{New(NewRedaction().Add(NewRule(Prefix("Tok\t"), Partial("tok")))), "Tok\tabcdef123456", "abcdef"},
		{New(NewRedaction().Identity()), "\n123-45-6789", "6789"},
	}
	for _, tt := range tests {
		got := tt.r.Name(tt.in)
		if got != marker("") {
			t.Errorf("Name(%q) = %q, want %q", tt.in, got, marker(""))
		}
		if strings.Contains(got, tt.secret) {
			t.Errorf("Name(%q) = %q, holds part of the secret", tt.in, got)
		}
	}
}

// A literal name that is a Rule's marker is protected as a marker, so it and a name the Rule claims
// share the marker: the marker never collides with a rewritten name, but it is not unique.
func TestALiteralMarkerNameAndAClaimedNameShareTheMarker(t *testing.T) {
	r := New(NewRedaction().Add(NewRule(Pattern(regexp.MustCompile(`abcdefghij`), nil), Mask("field"))))
	got := r.Text(`{"abcdefghij":1,"[REDACTED:field]":2}`)
	if want := `{"[REDACTED:field]":1,"[REDACTED:field]":2}`; got != want {
		t.Errorf("Text = %q, want %q", got, want)
	}
	if a, b := r.Name("abcdefghij"), r.Name("[REDACTED:field]"); a != b {
		t.Errorf("Name = %q and %q, want both the marker", a, b)
	}
}

// Name caches only a name holding no secret, and the cache holds at most nameCacheSize names, none
// longer than nameCacheKeyLen.
func TestRedactorNameCacheIsBounded(t *testing.T) {
	r := New(NewRedaction().Add(NewRule(Prefix("ghp_"), Partial("gh"))))
	for range 2 {
		if got, want := r.Name("ghp_abcdefghij"), "ghp_[REDACTED:gh]"; got != want {
			t.Errorf("Name = %q, want %q", got, want)
		}
	}
	if v, ok := r.names.Load("ghp_abcdefghij"); ok {
		t.Errorf("cache holds %v for a name holding a secret, want it absent", v)
	}
	for i := range 2 * nameCacheSize {
		name := fmt.Sprintf("status%d", i)
		if got := r.Name(name); got != name {
			t.Fatalf("Name(%q) = %q, want it unchanged", name, got)
		}
	}
	long := "ghp_" + strings.Repeat("a", nameCacheKeyLen)
	if got, want := r.Name(long), "ghp_[REDACTED:gh]"; got != want {
		t.Errorf("Name(long) = %q, want %q", got, want)
	}
	held := 0
	r.names.Range(func(k, _ any) bool {
		held++
		if len(k.(string)) > nameCacheKeyLen {
			t.Errorf("cache holds a name of %d bytes", len(k.(string)))
		}
		return true
	})
	if held != nameCacheSize || r.named.Load() != nameCacheSize {
		t.Errorf("cache holds %d names, counts %d, want %d", held, r.named.Load(), nameCacheSize)
	}
}

// Name caches a name holding no secret of nameCacheKeyLen bytes, and not one a byte longer.
func TestRedactorNameCachesNamesUpToTheKeyLength(t *testing.T) {
	r := New(NewRedaction().Add(NewRule(Prefix("ghp_"), Partial("gh"))))
	fits, over := strings.Repeat("a", nameCacheKeyLen), strings.Repeat("b", nameCacheKeyLen+1)
	r.Name(fits)
	r.Name(over)
	if _, ok := r.names.Load(fits); !ok {
		t.Errorf("cache lacks a name of %d bytes", len(fits))
	}
	if _, ok := r.names.Load(over); ok {
		t.Errorf("cache holds a name of %d bytes", len(over))
	}
	if r.named.Load() != 1 {
		t.Errorf("cache counts %d names, want 1", r.named.Load())
	}
}

// Name answers a cached name from the cache, without redacting it again.
func TestRedactorNameReadsTheCache(t *testing.T) {
	r := New(NewRedaction().Add(NewRule(Prefix("ghp_"), Partial("gh"))))
	r.names.Store("plain", "sentinel")
	r.named.Add(1)
	if got, want := r.Name("plain"), "sentinel"; got != want {
		t.Errorf("Name = %q, want the cached %q", got, want)
	}
}

// Goroutines filling the cache at once never leave it holding more than nameCacheSize names.
func TestRedactorNameCacheIsBoundedUnderConcurrentFill(t *testing.T) {
	r := New(NewRedaction().Add(NewRule(Prefix("ghp_"), Partial("gh"))))
	const workers = 16
	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			for i := range nameCacheSize {
				r.Name(fmt.Sprintf("status%d_%d", w, i))
			}
		})
	}
	wg.Wait()
	held := 0
	r.names.Range(func(_, _ any) bool {
		held++
		return true
	})
	if held > nameCacheSize || r.named.Load() > nameCacheSize {
		t.Errorf("cache holds %d names, counts %d, want at most %d", held, r.named.Load(), nameCacheSize)
	}
	if int64(held) != r.named.Load() {
		t.Errorf("cache holds %d names, counts %d, want them equal", held, r.named.Load())
	}
}

func TestRedactorHasPathRules(t *testing.T) {
	path := NewRedaction().Add(NewRule(Path("$.a"), Marker("")))
	for _, tt := range []struct {
		name string
		red  Redaction
		want bool
	}{
		{"no rule", NewRedaction(), false},
		{"other rules only", NewRedaction().HTTP().Identity(), false},
		{"a path rule", path, true},
		{"a path rule after others", NewRedaction().HTTP().With(path), true},
	} {
		if got := New(tt.red).HasPathRules(); got != tt.want {
			t.Errorf("%s: HasPathRules() = %v, want %v", tt.name, got, tt.want)
		}
	}
}

// TestPathMarkerAgreesWithJSONBytes pins that PathMarker claims a key path exactly as JSONBytes
// claims a null held at that path, with the same marker.
func TestPathMarkerAgreesWithJSONBytes(t *testing.T) {
	path := func(expr, tag string) Redaction {
		return NewRedaction().Add(NewRule(Path(expr), Marker(tag)))
	}
	name := func(key, tag string) Redaction {
		return NewRedaction().Add(NewRule(Name(key), Marker(tag)))
	}
	deep := slices.Repeat([]string{"a"}, maxJSONDepth)
	for _, tt := range []struct {
		name string
		red  Redaction
		path []string
	}{
		{"root", path("$", "root"), nil},
		{"above a member", path("$", "root"), []string{"a", "b"}},
		{"nested", path("$.patient.name", "p"), []string{"patient", "name"}},
		{"other branch", path("$.patient.name", "p"), []string{"visit", "name"}},
		{"above a claim", path("$.patient.name", "p"), []string{"patient"}},
		{"below a claim", path("$.patient", "p"), []string{"patient", "name"}},
		{"wildcard", path("$*.name", "p"), []string{"a", "b", "name"}},
		{"inner wildcard", path("$.a.*.c", "p"), []string{"a", "c"}},
		{"name before path", name("secret", "n").With(path("$.a.secret", "p")), []string{"a", "secret"}},
		{"path before name", path("$.a.secret", "p").With(name("secret", "n")), []string{"a", "secret"}},
		{"name above path", name("a", "n").With(path("$.a.b", "p")), []string{"a", "b"}},
		{"mask", NewRedaction().Add(NewRule(Path("$.a"), Mask("m"))), []string{"a"}},
		{"rewritten key by name", path("$.*.id", "p").Prefixes("ghp_"), []string{"ghp_abcdef", "id"}},
		{"path names key as written", path("$.ghp_abcdef", "p").Prefixes("ghp_"), []string{"ghp_abcdef"}},
		{"path names key as emitted", path("$['ghp_[REDACTED]']", "p").Prefixes("ghp_"), []string{"ghp_abcdef"}},
		{"written before emitted", path("$.ghp_abcdef", "w").With(path("$['ghp_[REDACTED]']", "e")).Prefixes("ghp_"),
			[]string{"ghp_abcdef"}},
		{"invalid UTF-8", path("$['a\ufffd\ufffdb']", "p"), []string{"a\xff\xfeb"}},
		{"invalid UTF-8 unclaimed", path("$['a\ufffdb']", "p"), []string{"a\xff\xfeb"}},
		{"deepest", path("$.b", "p"), deep},
		{"too deep", path("$.b", "p"), append(slices.Clone(deep), "a")},
		{"too deep below a claim", path("$.a", "p"), append(slices.Clone(deep), "a")},
	} {
		r := New(tt.red)
		wantMarker, want := probePath(t, r, tt.path)
		if marker, ok := r.PathMarker(tt.path); marker != wantMarker || ok != want {
			t.Errorf("%s: PathMarker() = %q, %v, want %q, %v", tt.name, marker, ok, wantMarker, want)
		}
	}
}

// probePath returns what JSONBytes makes of a null at path: the marker that replaces it or a node
// above it, and whether one does. A document JSONBytes refuses counts as claimed.
func probePath(t *testing.T, r *Redactor, path []string) (string, bool) {
	t.Helper()
	var doc strings.Builder
	for _, key := range path {
		doc.WriteString("{" + quoteJSON(key) + ":")
	}
	doc.WriteString("null" + strings.Repeat("}", len(path)))
	clean, _, err := r.JSONBytes([]byte(doc.String()))
	if err != nil {
		return redacted, true
	}
	// The members of the document are read token by token, as decoding it once per level is
	// quadratic in its depth.
	dec := json.NewDecoder(strings.NewReader(string(clean)))
	for {
		tok, err := dec.Token()
		if err != nil {
			t.Fatalf("read %q: %v", clean, err)
		}
		switch v := tok.(type) {
		case nil:
			return "", false
		case json.Delim:
			// The key of the one member.
			if _, err := dec.Token(); err != nil {
				t.Fatalf("read %q: %v", clean, err)
			}
		case string:
			return v, true
		}
	}
}
