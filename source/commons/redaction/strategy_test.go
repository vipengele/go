package redaction

import (
	"strings"
	"testing"
	"testing/quick"
	"unicode/utf8"
)

// partialCases returns the values of 0 to 20 runes and what [Partial] makes of each: none kept up to
// 3 runes, the first k when it keeps k of 2 or fewer, and ceil(k/2) at the front and floor(k/2) at
// the end beyond that.
func partialCases() []partialCase {
	return []partialCase{
		{0, "", ""},
		{1, "a", "*"},
		{2, "ab", "**"},
		{3, "abc", "***"},
		{4, "abcd", "a***"},
		{5, "abcde", "a****"},
		{6, "abcdef", "a*****"},
		{7, "abcdefg", "ab*****"},
		{8, "abcdefgh", "ab******"},
		{9, "abcdefghi", "ab*******"},
		{10, "abcdefghij", "ab*******j"},
		{11, "abcdefghijk", "ab********k"},
		{12, "abcdefghijkl", "ab*********l"},
		{13, "abcdefghijklm", "ab**********m"},
		{14, "abcdefghijklmn", "ab**********mn"},
		{15, "abcdefghijklmno", "ab***********no"},
		{16, "abcdefghijklmnop", "ab************op"},
		{17, "abcdefghijklmnopq", "abc************pq"},
		{18, "abcdefghijklmnopqr", "abc*************qr"},
		{19, "abcdefghijklmnopqrs", "abc**************rs"},
		{20, "abcdefghijklmnopqrst", "abc**************rst"},
	}
}

// partialCase is a value of n runes and what [Partial] makes of it.
type partialCase struct {
	n       int
	in, out string
}

// multiByte writes s with each ASCII letter a to t replaced by a rune of two, three or four bytes,
// and "*" left as it is.
func multiByte(s string) string {
	const runes = "αβγδεζηθικλμνξοπρστ界"
	letters := []rune(runes)
	return strings.Map(func(r rune) rune {
		if r == '*' {
			return r
		}
		if r == 't' {
			return '😀'
		}
		return letters[r-'a']
	}, s)
}

func TestPartialKeepsByRune(t *testing.T) {
	for _, tc := range partialCases() {
		for _, c := range []struct{ in, want string }{
			{tc.in, tc.out},
			{multiByte(tc.in), multiByte(tc.out)},
		} {
			if n := utf8.RuneCountInString(c.in); n != tc.n {
				t.Fatalf("case %q has %d runes, want %d", c.in, n, tc.n)
			}
			got, replaced := Partial("x").apply(c.in)
			if got != c.want {
				t.Errorf("Partial(%q) = %q, want %q", c.in, got, c.want)
			}
			if replaced != (tc.n > 0) {
				t.Errorf("Partial(%q) reports replaced %v, want %v", c.in, replaced, tc.n > 0)
			}
			if stars := strings.Count(got, "*"); 10*stars < 7*tc.n {
				t.Errorf("Partial(%q) replaces %d of %d runes, want at least 70%%", c.in, stars, tc.n)
			}
		}
	}
}

func TestMaskKeepsRuneLength(t *testing.T) {
	for _, tc := range partialCases() {
		for _, in := range []string{tc.in, multiByte(tc.in)} {
			got, replaced := Mask("x").apply(in)
			if want := strings.Repeat("*", tc.n); got != want {
				t.Errorf("Mask(%q) = %q, want %q", in, got, want)
			}
			if replaced != (tc.n > 0) {
				t.Errorf("Mask(%q) reports replaced %v, want %v", in, replaced, tc.n > 0)
			}
		}
	}
}

// TestStrategyOfItsOwnOutputChangesNothing pins idempotence: a Strategy applied to what it wrote
// writes the same text and reports nothing replaced.
func TestStrategyOfItsOwnOutputChangesNothing(t *testing.T) {
	for _, s := range []Strategy{Marker(""), Marker("x"), Mask("x"), Partial("x")} {
		once := func(v string) bool {
			first, _ := s.apply(v)
			second, replaced := s.apply(first)
			return second == first && !replaced
		}
		if err := quick.Check(once, nil); err != nil {
			t.Errorf("%+v: %v", s, err)
		}
		for _, tc := range partialCases() {
			if !once(tc.in) || !once(multiByte(tc.in)) {
				t.Errorf("%+v of %q changes its own output", s, tc.in)
			}
		}
	}
}

func TestStrategyMarkerDerivesFromTheTag(t *testing.T) {
	for _, s := range []Strategy{Marker("card"), Mask("card"), Partial("card")} {
		if got := s.marker(); got != "[REDACTED:card]" {
			t.Errorf("%+v marker = %q, want [REDACTED:card]", s, got)
		}
	}
	if got := Mask("").marker(); got != "[REDACTED]" {
		t.Errorf(`Mask("") marker = %q, want [REDACTED]`, got)
	}
	if got, _ := Marker("card").apply("4111"); got != "[REDACTED:card]" {
		t.Errorf("Marker(card) of 4111 = %q, want [REDACTED:card]", got)
	}
	if (Strategy{}).rewritesText() || Marker("x").rewritesText() || !Mask("x").rewritesText() ||
		!Partial("x").rewritesText() {
		t.Error("rewritesText reports a marker Strategy, or misses a mask or partial one")
	}
	for name, f := range map[string]func(){
		"mask upper tag":       func() { Mask("Upper") },
		"partial bracket tag":  func() { Partial("a]b") },
		"partial leading dash": func() { Partial("-a") },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s did not panic", name)
				}
			}()
			f()
		}()
	}
}

func TestStrategyApplyJSON(t *testing.T) {
	tests := []struct {
		name string
		s    Strategy
		raw  string
		want string
	}{
		{"marker of a string", Marker("x"), `"abc"`, `"[REDACTED:x]"`},
		{"marker of an array", Marker("x"), `["a",1]`, `"[REDACTED:x]"`},
		{"mask of a string", Mask("x"), `"abcd"`, `"****"`},
		{"mask counts escaped runes", Mask("x"), `"a\"\u00e9b"`, `"****"`},
		{"partial of a string", Partial("x"), `"abcdefghij"`, `"ab*******j"`},
		{"partial keeps escaped runes unescaped", Partial("x"), `"<b>cdefghi"`, `"<b*******i"`},
		{"mask of a number", Mask("x"), `12345`, `"*****"`},
		{"partial of a number", Partial("x"), `-1234567.5`, `"-1*******5"`},
		{"mask of an object", Mask("x"), `{"a":"b"}`, `"[REDACTED:x]"`},
		{"partial of a boolean", Partial("x"), `true`, `"[REDACTED:x]"`},
		{"mask of null", Mask(""), `null`, `"[REDACTED]"`},
		{"mask of each array element", Mask("x"), `["ab", 123, {"k":1}, ["c", false]]`,
			`["**","***","[REDACTED:x]",["*","[REDACTED:x]"]]`},
		{"mask of what is not one value", Mask("x"), `"a" "b"`, `"[REDACTED:x]"`},
		{"mask of a cut value", Mask("x"), `"abc`, `"[REDACTED:x]"`},
	}
	for _, tc := range tests {
		got := tc.s.applyJSON(tc.raw)
		if got != tc.want {
			t.Errorf("%s: applyJSON(%s) = %s, want %s", tc.name, tc.raw, got, tc.want)
		}
		if again := tc.s.applyJSON(got); again != got {
			t.Errorf("%s: applyJSON of its own output %s = %s", tc.name, got, again)
		}
	}
}
