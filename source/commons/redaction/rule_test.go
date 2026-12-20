package redaction

import (
	"regexp"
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
			"to 4111111111111111@example.com", "to [REDACTED:card]@example.com"},
		{"email before card", NewRedaction().Identity().Payment(),
			"to 4111111111111111@example.com", "to [REDACTED:email]"},
		{"later-starting match of the earlier rule", NewRedaction().
			Add(NewRule(Pattern(regexp.MustCompile(`bc`), nil), Marker("late"))).
			Add(NewRule(Pattern(regexp.MustCompile(`abc`), nil), Marker("early"))),
			"x abc y", "x a[REDACTED:late] y"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertLine(t, New(tt.red), tt.in, tt.want)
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
	if got := Marker("").replacement(); got != "[REDACTED]" {
		t.Errorf(`Marker("") = %q, want [REDACTED]`, got)
	}
}
