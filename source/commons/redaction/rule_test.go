package redaction

import (
	"regexp"
	"slices"
	"testing"
)

// TestRedactionFirstRuleClaimsAndOverlapsGoToTheEarlierRule pins the order of a Redaction's
// Rules: a name is claimed by the first name Rule that holds it, and of two overlapping matches
// inside one string the one of the earlier Rule is redacted, whichever starts first or is longer.
func TestRedactionFirstRuleClaimsAndOverlapsGoToTheEarlierRule(t *testing.T) {
	digits := regexp.MustCompile(`\d+`)
	tests := []struct {
		name string
		red  Redaction
		in   string
		want string
	}{
		{"name of a policy, then keys", NewRedaction().HTTP().Keys("Cookie"),
			"Cookie: x", "Cookie: [REDACTED:credential]"},
		{"name of keys, then a policy", NewRedaction().Keys("Cookie").HTTP(),
			"Cookie: x", "Cookie: [REDACTED]"},
		{"name rules in add order", NewRedaction().Add(NewRule(Name("tenant_id"), Marker("a"))).
			Add(NewRule(Name("TenantID"), Marker("b"))), `{"tenantId":"x"}`, `{"tenantId":"[REDACTED:a]"}`},
		{"name claims before an earlier content rule", NewRedaction().Prefixes("tok_").Keys("token"),
			"token: tok_abc", "token: [REDACTED]"},
		{"prefix, then a pattern inside its token", NewRedaction().Prefixes("tok_").Pattern("n", digits, nil),
			"use tok_ab12", "use tok_[REDACTED]"},
		{"pattern, then a prefix over it", NewRedaction().Pattern("n", digits, nil).Prefixes("tok_"),
			"use tok_ab12", "use tok_[REDACTED][REDACTED:n]"},
		{"shorter prefix first", NewRedaction().Prefixes("gh").Prefixes("ghp_"),
			"use ghp_abc", "use gh[REDACTED]"},
		{"longer prefix first", NewRedaction().Prefixes("ghp_").Prefixes("gh"),
			"use ghp_abc", "use ghp_[REDACTED]"},
		{"prefixes of one rule, longest first", NewRedaction().Prefixes("gh", "ghp_"),
			"use ghp_abc", "use ghp_[REDACTED]"},
		{"card before email", NewRedaction().Payment().Identity(),
			"to 4111111111111111@example.com", "to [REDACTED:card][REDACTED:email]"},
		{"email before card", NewRedaction().Identity().Payment(),
			"to 4111111111111111@example.com", "to [REDACTED:email]"},
		{"later-starting match of the earlier rule", NewRedaction().
			Add(NewRule(Pattern(regexp.MustCompile(`bc`), nil), Marker("late"))).
			Add(NewRule(Pattern(regexp.MustCompile(`abc`), nil), Marker("early"))),
			"x abc y", "x [REDACTED:early][REDACTED:late] y"},
		{"later-starting match of the earlier rule inside a longer match", NewRedaction().
			Add(NewRule(Pattern(regexp.MustCompile(`bc`), nil), Marker("late"))).
			Add(NewRule(Pattern(regexp.MustCompile(`abc\w*`), nil), Marker("early"))),
			"x abcdef y", "x [REDACTED:early][REDACTED:late][REDACTED:early] y"},
		{"longer match of the earlier rule", NewRedaction().
			Add(NewRule(Pattern(regexp.MustCompile(`abc\w*`), nil), Marker("early"))).
			Add(NewRule(Pattern(regexp.MustCompile(`bc`), nil), Marker("late"))),
			"x abcdef y", "x [REDACTED:early] y"},
		{"prefix, then a pattern inside a token that continues", NewRedaction().Prefixes("tok_").Pattern("n", digits, nil),
			"use tok_ab12.zz", "use tok_[REDACTED]"},
		{"pattern, then a prefix over a token that continues", NewRedaction().Pattern("n", digits, nil).Prefixes("tok_"),
			"use tok_ab12.zz", "use tok_[REDACTED][REDACTED:n][REDACTED]"},
		{"identity, then a prefix over a token holding an SSN", NewRedaction().HTTP().Identity().Prefixes("ghp_"),
			"tok ghp_abc.123-45-6789.SECRETTAIL", "tok ghp_[REDACTED][REDACTED:ssn][REDACTED]"},
		{"prefix, then identity inside its token", NewRedaction().HTTP().Prefixes("ghp_").Identity(),
			"tok ghp_abc.123-45-6789.SECRETTAIL", "tok ghp_[REDACTED]"},
		{"identity, then a pattern over a match holding an SSN", NewRedaction().Identity().
			Pattern("tkn", regexp.MustCompile(`tkn_[A-Za-z0-9-]{20,}`), nil),
			"tkn_AAAA-123-45-6789-SECRETTAILXYZ", "[REDACTED:tkn][REDACTED:ssn][REDACTED:tkn]"},
		{"identity, then a scheme over a token holding an SSN", NewRedaction().Identity().HTTP(),
			"Bearer abc-123-45-6789-rest", "Bearer [REDACTED:credential][REDACTED:ssn][REDACTED:credential]"},
		{"scheme, then identity inside its token", NewRedaction().HTTP().Identity(),
			"Bearer abc-123-45-6789-rest", "Bearer [REDACTED:credential]"},
		{"pattern, then a prefix up to it that another prefix extends", NewRedaction().Pattern("n", digits, nil).
			Prefixes("gh").Prefixes("ghp_"),
			"ghp_123secret", "ghp_[REDACTED:n][REDACTED]"},
		{"prefix running up to a marker in the text", NewRedaction().Prefixes("tok_"),
			"use tok_ab[REDACTED]zz.y", "use tok_[REDACTED][REDACTED][REDACTED]"},
		{"pattern, then a card that needs a boundary after its marker", NewRedaction().
			Pattern("a", regexp.MustCompile(`foo`), nil).Payment(),
			"foo4111111111111111 ", "[REDACTED:a][REDACTED:card] "},
		{"card that needs a boundary, then the pattern whose marker gives it", NewRedaction().Payment().
			Pattern("a", regexp.MustCompile(`foo`), nil),
			"foo4111111111111111 ", "[REDACTED:a][REDACTED:card] "},
		{"chain of boundaries, each given by the marker of a later rule", NewRedaction().Payment().
			Pattern("f", regexp.MustCompile(`\bfoo`), nil).Pattern("x", regexp.MustCompile(`x`), nil),
			"xfoo4111111111111111 ", "[REDACTED:x][REDACTED:f][REDACTED:card] "},
		{"prefix that another prefix extends, before a marker in the text", NewRedaction().Prefixes("gh").Prefixes("ghp_"),
			"ghp_[REDACTED]secret", "ghp_[REDACTED][REDACTED]"},
		{"prefix that another prefix extends, before a marker no rule writes", NewRedaction().Prefixes("gh").Prefixes("ghp_"),
			"ghp_[REDACTED:n]secret", "gh[REDACTED]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertLine(t, New(tt.red), tt.in, tt.want)
		})
	}
}

// TestRedactionBoundaryFromAMarkerIsIdempotentInEitherOrder pins that a card whose word boundary
// only the marker of another Rule gives is redacted in one pass, whichever Rule comes first, so
// redacting the output again changes nothing.
func TestRedactionBoundaryFromAMarkerIsIdempotentInEitherOrder(t *testing.T) {
	foo := regexp.MustCompile(`foo`)
	for name, red := range map[string]Redaction{
		"pattern first": NewRedaction().Pattern("a", foo, nil).Payment(),
		"card first":    NewRedaction().Payment().Pattern("a", foo, nil),
	} {
		r := New(red)
		once := r.Text("foo4111111111111111 ")
		if want := "[REDACTED:a][REDACTED:card] "; once != want {
			t.Errorf("%s: Text = %q, want %q", name, once, want)
		}
		if again := r.Text(once); again != once {
			t.Errorf("%s: Text(%q) = %q, want it unchanged", name, once, again)
		}
	}
}

// TestRedactionBoundaryFromARulesOwnMarkerIsIdempotent pins that a match whose word boundary only
// the marker of an earlier match of the same Rule gives is redacted in one pass, so redacting the
// output again changes nothing.
func TestRedactionBoundaryFromARulesOwnMarkerIsIdempotent(t *testing.T) {
	tests := []struct {
		name, in, want string
		red            Redaction
	}{
		{"one rule", "xy", "[REDACTED:a][REDACTED:a]",
			NewRedaction().Pattern("a", regexp.MustCompile(`\b[xy]`), nil)},
		{"after an earlier rule's match", "b xy", "[REDACTED:b] [REDACTED:j][REDACTED:j]",
			NewRedaction().Pattern("b", regexp.MustCompile(`b`), nil).Pattern("j", regexp.MustCompile(`\b[xy]`), nil)},
		{"two rules, each its own chain", "pq xyz", "[REDACTED:p][REDACTED:p] [REDACTED:x][REDACTED:x][REDACTED:x]",
			NewRedaction().Pattern("p", regexp.MustCompile(`\b[pq]`), nil).Pattern("x", regexp.MustCompile(`\b[xyz]`), nil)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := New(tt.red)
			once := r.Text(tt.in)
			if once != tt.want {
				t.Errorf("Text(%q) = %q, want %q", tt.in, once, tt.want)
			}
			if again := r.Text(once); again != once {
				t.Errorf("Text(%q) = %q, want it unchanged", once, again)
			}
		})
	}
}

// TestRedactionSweepReadsOnlyTheRulesASpanCanChange pins which Rules a sweep reads again: a
// pattern Rule is read again only when a span claimed since its last read can change what it
// matches, another Rule's or, for a pattern that reads the bytes beside a match, its own, and the
// sweeps stop once one claims nothing. Every Rule also matches the "w" at the end of the line,
// which its validator rejects and counts, so the count is the number of times the Rule read the
// line in one pass of the content Rules in modeRewrite: once as it is, once more with the spans
// before it replaced when there are any, and once per sweep.
func TestRedactionSweepReadsOnlyTheRulesASpanCanChange(t *testing.T) {
	tests := []struct {
		name  string
		in    string
		rules []string
		want  []int
	}{
		{"nothing claimed", "a b", []string{`x`, `y`}, []int{1, 1}},
		{"a claim its own pattern cannot see", "x", []string{`x`}, []int{1}},
		{"a claim its own pattern can see", "x", []string{`\bx`}, []int{2}},
		{"a later rule claims", "x y", []string{`x`, `y`}, []int{2, 2}},
		{"a later rule claims nothing", "x", []string{`x`, `y`}, []int{1, 2}},
		{"a later rule claims beside its own claim", "xy", []string{`\bx`, `y`}, []int{2, 2}},
		{"chains of two rules", "pq xyz", []string{`\b[pq]`, `\b[xyz]`}, []int{3, 4}},
		{"only the first rule claims in a sweep", "pq", []string{`\b[pq]`, `x`, `y`}, []int{3, 3, 3}},
		{"a chain longer than the sweeps", "xyz", []string{`\b[xyz]`}, []int{2}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reads := make([]int, len(tt.rules))
			red := NewRedaction()
			for i, p := range tt.rules {
				red = red.Pattern(string(rune('a'+i)), regexp.MustCompile(p+`|w`), func(m string) bool {
					if m == "w" {
						reads[i]++
					}
					return m != "w"
				})
			}
			New(red).contentSpans(tt.in+" w", shapeText, jsonString{}, modeRewrite)
			if !slices.Equal(reads, tt.want) {
				t.Errorf("contentSpans(%q) read the line %v times, want %v", tt.in+" w", reads, tt.want)
			}
		})
	}
}

func TestRedactionPolicyAddedTwiceAddsNothing(t *testing.T) {
	once := NewRedaction().HTTP().Identity().Health().Payment()
	for name, red := range map[string]Redaction{
		"repeated":    once.HTTP().Identity().Health().Payment(),
		"merged":      once.With(once),
		"interleaved": NewRedaction().HTTP().Keys("a").HTTP().With(NewRedaction().HTTP().Identity()).Identity().Health().Payment(),
	} {
		if got, want := len(red.rules), len(once.rules); name != "interleaved" && got != want {
			t.Errorf("%s: %d rules, want %d", name, got, want)
		}
		if got, want := len(red.rules), len(once.rules)+1; name == "interleaved" && got != want {
			t.Errorf("%s: %d rules, want %d", name, got, want)
		}
	}
}

func TestRedactionHTTPRepeatedThroughWithRedactsAsOnce(t *testing.T) {
	once := NewRedaction().HTTP()
	for name, red := range map[string]Redaction{
		"with":          once.With(NewRedaction().HTTP()),
		"with repeated": once.HTTP().With(once.HTTP()).With(once),
	} {
		if got, want := len(red.rules), len(once.rules); got != want {
			t.Errorf("%s: %d rules, want %d", name, got, want)
		}
		for _, in := range []string{"Authorization: x", "use Bearer t", `{"Cookie":"c","m":"basic u"}`} {
			if a, b := New(once).line(in), New(red).line(in); a != b {
				t.Errorf("%s: line(%q) = %q, want %q", name, in, b, a)
			}
		}
	}
}

func TestRedactionKeysAndPrefixesAddedTwiceRedactAsOnce(t *testing.T) {
	once := New(NewRedaction().Keys("tenant").Prefixes("ghp_"))
	twice := New(NewRedaction().Keys("tenant").Prefixes("ghp_").Keys("tenant").Prefixes("ghp_"))
	for _, in := range []string{"tenant: acme", "use ghp_abc", `{"tenant":1,"m":"ghp_x"}`} {
		if a, b := once.line(in), twice.line(in); a != b {
			t.Errorf("line(%q) = %q once and %q twice", in, a, b)
		}
	}
}

func TestZeroFinderAndRuleFindNothing(t *testing.T) {
	r := New(NewRedaction().Add(Rule{}).Add(NewRule(Finder{}, Marker("x"))))
	if r.HasRules() {
		t.Error("HasRules() = true for Rules that find nothing")
	}
	assertLine(t, r, "Authorization: x 4111111111111111", "Authorization: x 4111111111111111")
}

func TestFinderAndStrategyConstructorsRefuseInvalidInput(t *testing.T) {
	for name, f := range map[string]func(){
		"nil pattern":  func() { Pattern(nil, nil) },
		"upper tag":    func() { Marker("Upper") },
		"bracket tag":  func() { Marker("a]b") },
		"leading dash": func() { Marker("-a") },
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
	if got := Marker("").marker(); got != "[REDACTED]" {
		t.Errorf(`Marker("") = %q, want [REDACTED]`, got)
	}
}

// TestRedactionKeysAndPrefixesCopyTheirArguments pins that a Redaction does not see a change to
// the slice its Keys or Prefixes was given.
func TestRedactionKeysAndPrefixesCopyTheirArguments(t *testing.T) {
	names := []string{"secretfield"}
	prefixes := []string{"tok_"}
	red := NewRedaction().Keys(names...).Prefixes(prefixes...)
	names[0] = "other"
	prefixes[0] = "zzz_"

	got := New(red).Text("secretfield: x\ntok_abc")
	want := "secretfield: [REDACTED]\ntok_[REDACTED]"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// TestRedactionPatternMatchesUnionWithTheMatchesSpansReveal pins how a pattern Rule joins its
// matches in the text with those it finds with earlier Rules' spans replaced: a match only the text
// holds and one only the replaced text holds are both redacted, and two matches that touch keep a
// marker each.
func TestRedactionPatternMatchesUnionWithTheMatchesSpansReveal(t *testing.T) {
	foo := regexp.MustCompile(`foo`)
	tests := []struct {
		name string
		red  Redaction
		in   string
		want string
	}{
		{"match of the text before a match of the replaced text",
			NewRedaction().Pattern("f", foo, nil).Pattern("n", regexp.MustCompile(`foobar|\b4111\b`), nil),
			"foobar foo4111 ", "[REDACTED:f][REDACTED:n] [REDACTED:f][REDACTED:n] "},
		{"touching matches",
			NewRedaction().Pattern("f", foo, nil).Pattern("n", regexp.MustCompile(`bar|\d+\b`), nil),
			"bar4111foo", "[REDACTED:n][REDACTED:n][REDACTED:f]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertLine(t, New(tt.red), tt.in, tt.want)
		})
	}
}

// TestRedactionPrefixKeepsAWholePrefixAfterASpanEndingAtItsToken pins that a prefixed token whose
// match runs up to a marker after a whole prefix of r keeps that prefix, as it does with no span
// before it, when an earlier Rule's span ends where the token starts.
func TestRedactionPrefixKeepsAWholePrefixAfterASpanEndingAtItsToken(t *testing.T) {
	r := New(NewRedaction().Pattern("x", regexp.MustCompile(`gh`), nil).Prefixes("gh").Prefixes("ghp_"))
	assertLine(t, r, "ghp_[REDACTED]", "[REDACTED:x]p_[REDACTED]")
}

// TestRedactionNameOfAWordRuleThatIsNotAWord pins that a name of a Rule with ordinary words that
// is not one of those words, such as "phone number", matches after another word, as any name does.
func TestRedactionNameOfAWordRuleThatIsNotAWord(t *testing.T) {
	r := New(NewRedaction().Identity())
	assertLine(t, r, "call my phone number: 5551234", "call my phone number: [REDACTED:phone]")
	assertLine(t, r, "call my phone: 5551234", "call my phone: 5551234")
}

func TestPrefixRuleOfEmptyPrefixesFindsNothing(t *testing.T) {
	r := New(NewRedaction().Prefixes("", "").Add(NewRule(Prefix(""), Marker("x"))))
	if r.HasRules() {
		t.Error("HasRules() = true for prefix Rules of empty prefixes")
	}
	assertLine(t, r, "use ghp_abc", "use ghp_abc")
}

func TestRedactorHasValueRules(t *testing.T) {
	for _, tt := range []struct {
		name string
		red  Redaction
		want bool
	}{
		{"keys and prefixes", NewRedaction().HTTP().Keys("tenant").Prefixes("ghp_"), false},
		{"pattern", NewRedaction().Pattern("n", regexp.MustCompile(`\d+`), nil), true},
		{"policy pattern", NewRedaction().Payment(), true},
	} {
		if got := New(tt.red).HasValueRules(); got != tt.want {
			t.Errorf("%s: HasValueRules() = %v, want %v", tt.name, got, tt.want)
		}
	}
}
