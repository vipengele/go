package logging

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
)

func TestRedactorLineText(t *testing.T) {
	r := newRedactor(NewRedaction().HTTP().Prefixes("ghp_", "sk-").Keys("X-Api-Key"))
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
	r := newRedactor(NewRedaction().HTTP().Prefixes("ghp_"))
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
		r := newRedactor(NewRedaction().HTTP().Prefixes(prefixes...))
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
	r := newRedactor(NewRedaction().HTTP().Prefixes("ghp_"))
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

// TestRedactorToolPrefixExtendingAScheme pins that a tool prefix that extends an HTTP scheme
// is tried first and matched as given, while the scheme alone still matches in any letter case.
func TestRedactorToolPrefixExtendingAScheme(t *testing.T) {
	r := newRedactor(NewRedaction().HTTP().Prefixes("Basic ab_"))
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
	r := newRedactor(NewRedaction())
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
	if _, ok := r.keyMarker("Authorization"); ok {
		t.Error("keyMarker(Authorization) reports a key, want none")
	}
}

func TestRedactorHTTPRedactsTheCredentials(t *testing.T) {
	r := newRedactor(NewRedaction().HTTP())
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
		if mk, ok := r.keyMarker(key); !ok || mk != "[REDACTED:credential]" {
			t.Errorf("keyMarker(%q) = %q, %v, want [REDACTED:credential], true", key, mk, ok)
		}
	}
}

// stringer formats as a token-bearing string.
type stringer struct{}

func (stringer) String() string { return "via ghp_stringer" }

// valuer resolves to a group holding a token.
type valuer struct{}

func (valuer) LogValue() slog.Value {
	return slog.GroupValue(slog.String("inner", "ghp_valuer"), slog.String("cookie", "c=1"))
}

// plain is a struct whose %+v form carries a token.
type plain struct{ Token string }

// logJSON logs through a redacting handler over a JSON handler and returns the decoded record.
func logJSON(t *testing.T, red Redaction, use func(*slog.Logger)) (string, map[string]any) {
	t.Helper()
	var buf bytes.Buffer
	h := newRedactingHandler(slog.NewJSONHandler(&buf, nil), newRedactor(red), FormatJSON)
	use(slog.New(h))
	out := buf.String()
	var rec map[string]any
	if err := json.Unmarshal(buf.Bytes(), &rec); err != nil {
		t.Fatalf("output %q is not one JSON record: %v", out, err)
	}
	return out, rec
}

func assertNoSecret(t *testing.T, out string) {
	t.Helper()
	for _, secret := range []string{"abc", "ghp_valuer", "ghp_stringer", "ghp_err", "ghp_plain", "c=1", "s3cret"} {
		if strings.Contains(out, secret) {
			t.Errorf("output %q leaks %q", out, secret)
		}
	}
}

func TestHandlerRedactsMessage(t *testing.T) {
	out, rec := logJSON(t, NewRedaction().HTTP().Prefixes("ghp_"), func(l *slog.Logger) {
		l.Info("calling with Bearer abc and ghp_abc")
	})
	assertNoSecret(t, out)
	if got, want := rec["msg"], "calling with Bearer [REDACTED:credential] and ghp_[REDACTED]"; got != want {
		t.Errorf("msg = %q, want %q", got, want)
	}
}

func TestHandlerRedactsAttributes(t *testing.T) {
	out, rec := logJSON(t, NewRedaction().HTTP().Prefixes("ghp_"), func(l *slog.Logger) {
		l.Info("m",
			slog.String("token", "ghp_abc"),
			slog.String("AUTHORIZATION", "s3cret"),
			slog.Int("count", 3),
			slog.String("note", "bare ghp_ stays"),
			slog.String("auth", "bearer abc"),
		)
	})
	assertNoSecret(t, out)
	for key, want := range map[string]any{
		"token":         "ghp_[REDACTED]",
		"AUTHORIZATION": "[REDACTED:credential]",
		"count":         float64(3),
		"note":          "bare ghp_ stays",
		"auth":          "bearer [REDACTED:credential]",
	} {
		if got := rec[key]; got != want {
			t.Errorf("%s = %v, want %v", key, got, want)
		}
	}
}

func TestHandlerIdentityRedactsWordKeyAttributes(t *testing.T) {
	out, rec := logJSON(t, NewRedaction().HTTP().Identity(), func(l *slog.Logger) {
		l.Info("bound to IP address: 10.0.0.1 by git@github.com: ok",
			slog.String("address", ":8080"),
			slog.String("phone", "555 0100"),
			slog.String("remote", "git@github.com:org/repo.git"),
		)
	})
	if strings.Contains(out, ":8080") || strings.Contains(out, "555 0100") {
		t.Errorf("output %q leaks a word key's value", out)
	}
	for key, want := range map[string]any{
		"msg":     "bound to IP address: 10.0.0.1 by git@github.com: ok",
		"address": "[REDACTED:address]",
		"phone":   "[REDACTED:phone]",
		"remote":  "git@github.com:org/repo.git",
	} {
		if got := rec[key]; got != want {
			t.Errorf("%s = %v, want %v", key, got, want)
		}
	}
}

func TestHandlerRedactsFormattedValues(t *testing.T) {
	out, rec := logJSON(t, NewRedaction().HTTP().Prefixes("ghp_"), func(l *slog.Logger) {
		l.Info("m",
			slog.Any("err", errors.New("failed with ghp_err")),
			slog.Any("str", stringer{}),
			slog.Any("val", valuer{}),
			slog.Any("plain", plain{Token: "ghp_plain"}),
			slog.Any("clean", plain{Token: "nothing"}),
		)
	})
	assertNoSecret(t, out)
	if got, want := rec["err"], "failed with ghp_[REDACTED]"; got != want {
		t.Errorf("err = %v, want %v", got, want)
	}
	// The JSON handler encodes a Stringer as JSON, not by its String method.
	if str, ok := rec["str"].(map[string]any); !ok || len(str) != 0 {
		t.Errorf("str = %v, want an empty object", rec["str"])
	}
	val, ok := rec["val"].(map[string]any)
	if !ok {
		t.Fatalf("val = %v, want a group", rec["val"])
	}
	if got, want := val["inner"], "ghp_[REDACTED]"; got != want {
		t.Errorf("val.inner = %v, want %v", got, want)
	}
	if got, want := val["cookie"], "[REDACTED:credential]"; got != want {
		t.Errorf("val.cookie = %v, want %v", got, want)
	}
	plainRec, ok := rec["plain"].(map[string]any)
	if !ok || plainRec["Token"] != "ghp_[REDACTED]" {
		t.Errorf("plain = %v, want an object with Token ghp_[REDACTED]", rec["plain"])
	}
	clean, ok := rec["clean"].(map[string]any)
	if !ok || clean["Token"] != "nothing" {
		t.Errorf("clean = %v, want the value unchanged", rec["clean"])
	}
}

func TestHandlerRedactsGroupedAttributes(t *testing.T) {
	out, rec := logJSON(t, NewRedaction().HTTP().Prefixes("ghp_"), func(l *slog.Logger) {
		l.Info("m", slog.Group("req",
			slog.Group("headers", slog.String("Set-Cookie", "abc"), slog.String("Accept", "*/*")),
			slog.String("url", "https://x/?t=ghp_abc"),
		))
	})
	assertNoSecret(t, out)
	req, _ := rec["req"].(map[string]any)
	headers, _ := req["headers"].(map[string]any)
	if got, want := headers["Set-Cookie"], "[REDACTED:credential]"; got != want {
		t.Errorf("req.headers.Set-Cookie = %v, want %v", got, want)
	}
	if got, want := headers["Accept"], "*/*"; got != want {
		t.Errorf("req.headers.Accept = %v, want %v", got, want)
	}
	if got, want := req["url"], "https://x/?t=ghp_[REDACTED]"; got != want {
		t.Errorf("req.url = %v, want %v", got, want)
	}
}

func TestHandlerWithAttrsAndWithGroup(t *testing.T) {
	out, rec := logJSON(t, NewRedaction().HTTP().Prefixes("ghp_"), func(l *slog.Logger) {
		l.With(slog.String("early", "ghp_abc"), slog.String("cookie", "abc")).
			WithGroup("g").
			With(slog.String("mid", "Bearer abc")).
			Info("m", slog.String("late", "ghp_abc"))
	})
	assertNoSecret(t, out)
	if got, want := rec["early"], "ghp_[REDACTED]"; got != want {
		t.Errorf("early = %v, want %v", got, want)
	}
	if got, want := rec["cookie"], "[REDACTED:credential]"; got != want {
		t.Errorf("cookie = %v, want %v", got, want)
	}
	g, ok := rec["g"].(map[string]any)
	if !ok {
		t.Fatalf("g = %v, want a group", rec["g"])
	}
	if got, want := g["mid"], "Bearer [REDACTED:credential]"; got != want {
		t.Errorf("g.mid = %v, want %v", got, want)
	}
	if got, want := g["late"], "ghp_[REDACTED]"; got != want {
		t.Errorf("g.late = %v, want %v", got, want)
	}
}

func TestHandlerEnabledDelegates(t *testing.T) {
	next := slog.NewTextHandler(&bytes.Buffer{}, &slog.HandlerOptions{Level: slog.LevelWarn})
	h := newRedactingHandler(next, newRedactor(NewRedaction().HTTP()), FormatText)
	if h.Enabled(context.Background(), slog.LevelInfo) {
		t.Error("Enabled(info) = true under a warn handler, want false")
	}
	if !h.Enabled(context.Background(), slog.LevelError) {
		t.Error("Enabled(error) = false under a warn handler, want true")
	}
}

func TestHandlerTextOutput(t *testing.T) {
	var buf bytes.Buffer
	h := newRedactingHandler(slog.NewTextHandler(&buf, nil), newRedactor(NewRedaction().HTTP()), FormatText)
	slog.New(h).Info("m", slog.String("Cookie", "abc"), slog.String("auth", "Basic abc"))
	out := buf.String()
	assertNoSecret(t, out)
	if !strings.Contains(out, "Cookie=[REDACTED:credential]") || !strings.Contains(out, `auth="Basic [REDACTED:credential]"`) {
		t.Errorf("output %q does not carry the redacted attributes", out)
	}
}

func TestHandlerRedactsACardBesideOtherDigits(t *testing.T) {
	out, rec := logJSON(t, NewRedaction().Payment(), func(l *slog.Logger) {
		l.Info("charge card 4111 1111 1111 1111 123", "ref", "ref 12 4111111111111111", "n", "4111111111111111 123")
	})
	if strings.Contains(out, "4111") {
		t.Errorf("JSON output %q leaks the card", out)
	}
	for key, want := range map[string]string{
		"msg": "charge card [REDACTED:card] 123", "ref": "ref 12 [REDACTED:card]", "n": "[REDACTED:card] 123",
	} {
		if got := rec[key]; got != want {
			t.Errorf("%s = %v, want %q", key, got, want)
		}
	}

	var buf bytes.Buffer
	h := newRedactingHandler(slog.NewTextHandler(&buf, nil), newRedactor(NewRedaction().Payment()), FormatText)
	slog.New(h).Info("charge card 4111 1111 1111 1111 123", "ref", "ref 12 4111111111111111")
	if text := buf.String(); strings.Contains(text, "4111") ||
		!strings.Contains(text, `msg="charge card [REDACTED:card] 123"`) || !strings.Contains(text, `ref="ref 12 [REDACTED:card]"`) {
		t.Errorf("text output %q does not carry the redacted card", text)
	}
}

func TestRedactorLineByShape(t *testing.T) {
	r := newRedactor(NewRedaction().HTTP().Prefixes("ghp_").Keys("X-Api-Key"))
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

// headers nests a header map behind a pointer, which %+v prints as an address and the JSON
// encoder follows.
type headers struct {
	In *struct{ H map[string][]string }
}

// textToken writes a token through MarshalText that its %+v form does not show.
type textToken struct{ id int }

func (textToken) MarshalText() ([]byte, error) { return []byte("ghp_text"), nil }

// failingText fails MarshalText with a token in the error.
type failingText struct{}

func (failingText) MarshalText() ([]byte, error) { return nil, errors.New("bad ghp_fail") }

// appendToken writes a token through AppendText that its %+v form does not show.
type appendToken struct{}

func (appendToken) AppendText(b []byte) ([]byte, error) { return append(b, "ghp_append"...), nil }

// failingAppend fails AppendText with a token in the error.
type failingAppend struct{}

func (failingAppend) AppendText([]byte) ([]byte, error) { return nil, errors.New("bad ghp_afail") }

// cleanFailingText fails MarshalText with an error that holds no secret.
type cleanFailingText struct{}

func (cleanFailingText) MarshalText() ([]byte, error) { return nil, errors.New("clean failure") }

// panickingText panics in MarshalText.
type panickingText struct{}

func (panickingText) MarshalText() ([]byte, error) { panic("marshal blew up") }

// nilErr panics in Error on a nil receiver.
type nilErr struct{ msg string }

func (e *nilErr) Error() string { return e.msg }

func TestHandlerJSONRedactsTheEncodedForm(t *testing.T) {
	out, rec := logJSON(t, NewRedaction().HTTP().Prefixes("ghp_"), func(l *slog.Logger) {
		l.Info("m",
			slog.Any("req", headers{In: &struct{ H map[string][]string }{H: map[string][]string{"Cookie": {"abc"}}}}),
			slog.Any("text", textToken{}),
			slog.Any("fail", failingText{}),
		)
	})
	assertNoSecret(t, out)
	for _, s := range []string{"ghp_text", "ghp_fail"} {
		if strings.Contains(out, s) {
			t.Errorf("output %q leaks %q", out, s)
		}
	}
	req, _ := rec["req"].(map[string]any)
	in, _ := req["In"].(map[string]any)
	h, _ := in["H"].(map[string]any)
	if h["Cookie"] != "[REDACTED:credential]" {
		t.Errorf("req = %v, want In.H.Cookie redacted", rec["req"])
	}
	if got, want := rec["text"], "ghp_[REDACTED]"; got != want {
		t.Errorf("text = %v, want %v", got, want)
	}
}

// marshalingError is an error that is also a json.Marshaler, which the JSON handler writes by its
// MarshalJSON and not by its Error text.
type marshalingError struct{ body string }

func (marshalingError) Error() string { return "marshaling failure text" }

func (e marshalingError) MarshalJSON() ([]byte, error) { return []byte(e.body), nil }

// TestHandlerJSONRedactsTheMarshalingOfAnError pins that an error that is a json.Marshaler keeps
// the JSON object its MarshalJSON writes, redacted, and is not replaced by its Error text.
func TestHandlerJSONRedactsTheMarshalingOfAnError(t *testing.T) {
	out, rec := logJSON(t, NewRedaction().HTTP().Prefixes("ghp_"), func(l *slog.Logger) {
		l.Info("m", slog.Any("err", marshalingError{body: `{"code":7,"token":"ghp_abc","Cookie":"abc"}`}))
	})
	assertNoSecret(t, out)
	if strings.Contains(out, "marshaling failure text") {
		t.Errorf("output %q carries the Error text, want the MarshalJSON object", out)
	}
	errRec, ok := rec["err"].(map[string]any)
	if !ok {
		t.Fatalf("err = %v, want the object MarshalJSON writes", rec["err"])
	}
	if got, want := errRec["code"], float64(7); got != want {
		t.Errorf("err.code = %v, want %v", got, want)
	}
	if got, want := errRec["token"], "ghp_[REDACTED]"; got != want {
		t.Errorf("err.token = %v, want %v", got, want)
	}
	if got, want := errRec["Cookie"], "[REDACTED:credential]"; got != want {
		t.Errorf("err.Cookie = %v, want %v", got, want)
	}
}

// namedBytes is a type whose underlying type is a byte slice, which the text handler writes as
// the quoted bytes.
type namedBytes []byte

func TestHandlerTextRedactsTheWrittenForm(t *testing.T) {
	var buf bytes.Buffer
	h := newRedactingHandler(slog.NewTextHandler(&buf, nil), newRedactor(NewRedaction().HTTP().Prefixes("ghp_")), FormatText)
	slog.New(h).Info("m",
		slog.Any("text", textToken{}),
		slog.Any("bytes", []byte("Bearer abc")),
		slog.Any("named", namedBytes("Bearer abc")),
		slog.Any("plain", plain{Token: "ghp_plain"}),
		slog.Any("fail", failingText{}),
		slog.Any("appended", appendToken{}),
		slog.Any("appendfail", failingAppend{}),
	)
	out := buf.String()
	for _, s := range []string{"ghp_text", "abc", "ghp_plain", "ghp_fail", "ghp_append", "ghp_afail"} {
		if strings.Contains(out, s) {
			t.Errorf("output %q leaks %q", out, s)
		}
	}
	for _, want := range []string{
		"text=ghp_[REDACTED]", `bytes="Bearer [REDACTED:credential]"`, `named="Bearer [REDACTED:credential]"`,
		"plain={Token:ghp_[REDACTED]}", "appended=ghp_[REDACTED]", `appendfail="!ERROR:bad ghp_[REDACTED]"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output %q lacks %q", out, want)
		}
	}
}

// TestHandlerJSONHandsOnAnInvalidRedactionAsAString pins that a value whose redacted encoding is
// not valid JSON, here a prefix matched inside a number, is written as a string, so the record
// stays valid JSON and carries the redacted text.
func TestHandlerJSONHandsOnAnInvalidRedactionAsAString(t *testing.T) {
	_, rec := logJSON(t, NewRedaction().HTTP().Prefixes("1."), func(l *slog.Logger) {
		l.Info("m", slog.Any("v", map[string]float64{"n": 1.5}))
	})
	if got, want := rec["v"], `{"n":1.[REDACTED]}`; got != want {
		t.Errorf("v = %v, want %q", got, want)
	}
}

// TestHandlerKeepsCleanValuesAsWritten pins that a value with no secret is written by the
// redacting handler exactly as the handler beneath it writes it alone.
func TestHandlerKeepsCleanValuesAsWritten(t *testing.T) {
	attrs := []any{
		slog.Any("struct", plain{Token: "x <&> y"}),
		slog.Any("ptr", &plain{Token: "p"}),
		slog.Any("map", map[string]any{"b": []int{1, 2}, "a": nil}),
		slog.Any("err", errors.New("plain failure")),
		slog.Any("nilerr", (*nilErr)(nil)),
		slog.Any("marshalerr", marshalingError{body: `{"code": 7, "msg": "x <&> y"}`}),
		slog.Any("str", stringer{}),
		slog.Any("bytes", []byte("raw bytes")),
		slog.Any("named", namedBytes("named bytes")),
		slog.Any("body", struct{ Body []byte }{Body: []byte("clean body")}),
		slog.Any("nested", &struct {
			M map[string]namedBytes
			A [4]byte
			X any
			s []struct{ B []byte }
		}{M: map[string]namedBytes{"k": namedBytes("v")}, A: [4]byte{1, 2, 3, 4}, X: []byte("x"), s: []struct{ B []byte }{{B: []byte("b")}}}),
		slog.Any("array", [3]byte{'a', 'b', 'c'}),
		slog.Any("arrays", &struct {
			K [10]byte
			P *[3]byte
			M map[string][2]byte
			X any
		}{K: [10]byte{'k'}, P: &[3]byte{1, 2, 3}, M: map[string][2]byte{"m": {4, 5}}, X: [1]byte{6}}),
		slog.Any("raw", json.RawMessage(`{"k": [1, 2]}`)),
		slog.Any("nil", nil),
		slog.Any("text", textToken{id: 1}),
		slog.Any("cleanfail", cleanFailingText{}),
		slog.Any("panics", panickingText{}),
	}
	assertWrittenAsAlone(t, NewRedaction().HTTP().Prefixes("zzz_"), attrs...)
}

// TestHandlerHandsOnAPanickingValue pins that a value whose rendering panics is handed on
// unchanged, so the handler beneath writes its own panic text, even when a prefix of the
// redactor matches the text of the failure.
func TestHandlerHandsOnAPanickingValue(t *testing.T) {
	assertWrittenAsAlone(t, NewRedaction().HTTP().Prefixes("render"),
		slog.Any("panics", panickingText{}))
}

// assertWrittenAsAlone fails t unless a record of attrs is written by a redacting handler with the
// redactor of red exactly as the handler beneath it writes it alone, under each format.
func assertWrittenAsAlone(t *testing.T, red Redaction, attrs ...any) {
	t.Helper()
	noTime := &slog.HandlerOptions{ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
		if a.Key == slog.TimeKey && len(groups) == 0 {
			return slog.Attr{}
		}
		return a
	}}
	for _, tt := range []struct {
		format Format
		next   func(*bytes.Buffer) slog.Handler
	}{
		{FormatJSON, func(b *bytes.Buffer) slog.Handler { return slog.NewJSONHandler(b, noTime) }},
		{FormatText, func(b *bytes.Buffer) slog.Handler { return slog.NewTextHandler(b, noTime) }},
	} {
		t.Run(tt.format.String(), func(t *testing.T) {
			var plainOut, redactedOut bytes.Buffer
			slog.New(tt.next(&plainOut)).Info("m", attrs...)
			slog.New(newRedactingHandler(tt.next(&redactedOut), newRedactor(red), tt.format)).Info("m", attrs...)
			if got, want := redactedOut.String(), plainOut.String(); got != want {
				t.Errorf("redacting handler wrote\n%s\nwant\n%s", got, want)
			}
		})
	}
}

// TestRedactorDecodeBytes pins that a JSON string that is the base64 form of bytes holding a
// secret becomes those bytes, redacted, as a JSON string, wherever it sits, while every other
// string, including base64 of clean bytes and base64 that follows an escaped quote inside a
// string, is left as it is.
func TestRedactorDecodeBytes(t *testing.T) {
	r := newRedactor(NewRedaction().HTTP())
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
			got := r.decodeBytes(tt.in)
			if got != tt.want {
				t.Errorf("decodeBytes(%q) = %q, want %q", tt.in, got, tt.want)
			}
			if !json.Valid([]byte(got)) {
				t.Errorf("decodeBytes(%q) = %q, not valid JSON", tt.in, got)
			}
		})
	}
}

// arrayCodes is a byte array whose elements are of a named byte type with no methods, which the
// JSON encoder writes as decimal byte values.
type arrayCodes [10]octet

type octet byte

// textOctet is a byte type with MarshalText, which the JSON encoder writes element by element.
type textOctet byte

func (textOctet) MarshalText() ([]byte, error) { return []byte("o"), nil }

// ptrOctet is a byte type with MarshalText on its pointer, which the JSON encoder uses only for
// an addressable element.
type ptrOctet byte

func (*ptrOctet) MarshalText() ([]byte, error) { return []byte("o"), nil }

// ptrArray is a byte array with MarshalText on its pointer, which the JSON encoder uses only for
// an addressable array.
type ptrArray [10]byte

func (*ptrArray) MarshalText() ([]byte, error) { return []byte("ptr-array"), nil }

// valueArray is a byte array with MarshalJSON, which the JSON encoder writes by that method.
type valueArray [10]byte

func (valueArray) MarshalJSON() ([]byte, error) { return []byte(`"value-array"`), nil }

// arrayField holds a byte array behind an exported field.
type arrayField struct{ A [10]byte }

// marshalsArrays holds a byte array the JSON encoder never reads, as MarshalJSON writes the value.
type marshalsArrays struct{ A [10]byte }

func (marshalsArrays) MarshalJSON() ([]byte, error) { return []byte(`"own"`), nil }

// ptrMarshalsArrays is marshalsArrays with MarshalJSON on its pointer. A struct that embeds it has
// the method on its own pointer, and the JSON encoder writes the embedded fields of a value that
// is not addressable.
type ptrMarshalsArrays struct{ A [10]byte }

func (*ptrMarshalsArrays) MarshalJSON() ([]byte, error) { return []byte(`"own"`), nil }

type embedsPtrMarshalsArrays struct{ ptrMarshalsArrays }

// unexportedArray is a byte array type of an unexported name, which the JSON encoder skips when it
// is embedded, as it is not a struct.
type unexportedArray [10]byte

// selfEmbed embeds a pointer to its own type, whose fields the JSON encoder drops as the shallower
// field A shares their names, so a value that holds itself through it still encodes.
type selfEmbed struct {
	*selfEmbed
	A [10]byte
}

// shadowed is embedded by shadows, whose field X hides shadowed's X from the JSON encoder.
type shadowed struct{ X any }

type shadows struct {
	shadowed
	X int
	A [10]byte
}

// firstField and holdsFirst share an address: a pointer to a holdsFirst and one to its first field.
type firstField struct{ A [10]byte }

type holdsFirst struct {
	F firstField
	B [10]byte
}

// TestRedactorJSONBytes pins which byte arrays the walk of a value finds holding a secret: those
// the JSON encoder writes as decimal byte values, through the fields, elements, map values,
// pointers and interfaces it reads, and none it writes through a method, in base64 or not at all.
// The encoded value holds the decimal form exactly when the walk finds it.
func TestRedactorJSONBytes(t *testing.T) {
	r := newRedactor(NewRedaction().HTTP())
	secret := [10]byte([]byte("Bearer tok"))
	codes := "[66,101,97,114,101,114,32,116,111,107]"
	var octets arrayCodes
	var ptrOctets [10]ptrOctet
	var textOctets [10]textOctet
	for i, c := range secret {
		octets[i], ptrOctets[i], textOctets[i] = octet(c), ptrOctet(c), textOctet(c)
	}
	self := &selfEmbed{A: secret}
	self.selfEmbed = self
	selfMap := map[string]any{}
	selfMap["m"] = selfMap
	selfSlice := []any{nil}
	selfSlice[0] = selfSlice
	shared := make([][10]byte, 2)
	shared[1] = secret
	holder := &holdsFirst{B: secret}
	tests := []struct {
		name  string
		value any
		found int
	}{
		{"array", secret, 1},
		{"clean array", [10]byte{1, 2}, 0},
		{"named element type", octets, 1},
		{"element with pointer method, not addressable", ptrOctets, 1},
		{"element with pointer method, addressable", &ptrOctets, 0},
		{"element with value method", textOctets, 0},
		{"array with pointer method, not addressable", ptrArray(secret), 1},
		{"array with pointer method, addressable", new(ptrArray(secret)), 0},
		{"array with value method", valueArray(secret), 0},
		{"byte slice", secret[:], 0},
		{"struct field", arrayField{A: secret}, 1},
		{"unexported field", struct{ a [10]byte }{a: secret}, 0},
		{"field tagged -", struct {
			A [10]byte `json:"-"`
		}{A: secret}, 0},
		{"embedded unexported struct", struct{ firstField }{firstField{A: secret}}, 1},
		{"embedded unexported pointer to struct", struct{ *firstField }{&firstField{A: secret}}, 1},
		{"embedded unexported array type", struct{ unexportedArray }{unexportedArray(secret)}, 0},
		{"struct with value method", marshalsArrays{A: secret}, 0},
		{"embedded pointer method, not addressable", embedsPtrMarshalsArrays{ptrMarshalsArrays{A: secret}}, 1},
		{"embedded pointer method, addressable", &embedsPtrMarshalsArrays{ptrMarshalsArrays{A: secret}}, 0},
		{"map value", map[string][10]byte{"a": secret, "b": {}}, 1},
		{"map value with pointer method", map[string]ptrArray{"a": ptrArray(secret)}, 1},
		{"slice of structs", []arrayField{{}, {A: secret}}, 1},
		{"interface", struct{ X any }{X: secret}, 1},
		{"pointer below the top", struct{ P *[10]byte }{P: &secret}, 1},
		{"nil pointer", (*arrayField)(nil), 0},
		{"nil interface", struct{ X any }{}, 0},
		{"value holding itself through an embedded pointer", self, 1},
		{"map holding itself in a shadowed field", shadows{shadowed: shadowed{X: selfMap}, A: secret}, 1},
		{"slice holding itself in a shadowed field", shadows{shadowed: shadowed{X: selfSlice}, A: secret}, 1},
		{"shorter slice of one array first", struct{ A, B [][10]byte }{A: shared[:1], B: shared}, 1},
		{"pointer to the first field first", struct {
			F *firstField
			H *holdsFirst
		}{F: &holder.F, H: holder}, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			encoded, err := encodeJSON(tt.value)
			if err != nil {
				t.Fatalf("encode %#v: %v", tt.value, err)
			}
			if written := strings.Contains(encoded, codes); written != (tt.found > 0) {
				t.Fatalf("encoded %s, want the decimal form written %v", encoded, tt.found > 0)
			}
			subs := r.jsonBytes(tt.value)
			if len(subs) != tt.found {
				t.Fatalf("jsonBytes(%#v) = %v, want %d", tt.value, subs, tt.found)
			}
			for _, sub := range subs {
				if sub.form != codes || sub.clean != `"Bearer [REDACTED:credential]"` {
					t.Errorf("sub = %+v, want form %s and clean %q", sub, codes, `"Bearer [REDACTED:credential]"`)
				}
			}
		})
	}
}

// TestReplaceOutsideStrings pins that only an occurrence starting outside a JSON string is
// replaced, whatever escapes the strings before it hold.
func TestReplaceOutsideStrings(t *testing.T) {
	tests := []struct {
		name, in, want string
	}{
		{"value", `[1,2]`, `"x"`},
		{"each value", `{"a":[1,2],"b":[[1,2],3]}`, `{"a":"x","b":["x",3]}`},
		{"inside a string", `{"a":"[1,2]"}`, `{"a":"[1,2]"}`},
		{"after an escaped quote", `{"a":"\"[1,2]"}`, `{"a":"\"[1,2]"}`},
		{"after an escaped backslash", `{"a":"\\","b":[1,2]}`, `{"a":"\\","b":"x"}`},
		{"longer array", `[1,2,3]`, `[1,2,3]`},
		{"at the end after text", `{"a":[1,2]}`, `{"a":"x"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := replaceOutsideStrings(tt.in, "[1,2]", `"x"`); got != tt.want {
				t.Errorf("replaceOutsideStrings(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

// TestEncodeJSONError pins that a value json cannot encode yields no text alongside the error.
func TestEncodeJSONError(t *testing.T) {
	tests := []struct {
		name  string
		value any
	}{
		{"channel", make(chan int)},
		{"func", func() {}},
		{"channel below the top", map[string]any{"a": make(chan int)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, err := encodeJSON(tt.value)
			if err == nil {
				t.Fatalf("encodeJSON(%T) = %q, want an error", tt.value, s)
			}
			if s != "" {
				t.Errorf("encodeJSON(%T) = %q with an error, want no text", tt.value, s)
			}
		})
	}
}

type captureHandler struct{ attrs *[]slog.Attr }

func (captureHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h captureHandler) Handle(_ context.Context, r slog.Record) error {
	r.Attrs(func(a slog.Attr) bool {
		*h.attrs = append(*h.attrs, a)
		return true
	})
	return nil
}

func (h captureHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h captureHandler) WithGroup(string) slog.Handler      { return h }

func TestRedactorIntegerValuesHoldingACardNumber(t *testing.T) {
	var got []slog.Attr
	l := Wrap(slog.DiscardHandler, HandlerOptions{
		Redaction:  NewRedaction().Payment(),
		Downstream: []slog.Handler{captureHandler{&got}},
	})
	l.InfoContext(t.Context(), "m", "card", int64(4111111111111111), "ucard", uint64(4111111111111111), "n", int64(42), "u", uint64(7),
		"fcard", float64(4111111111111111), "f", 42.5)
	want := map[string]slog.Kind{
		"card": slog.KindString, "ucard": slog.KindString, "n": slog.KindInt64, "u": slog.KindUint64,
		"fcard": slog.KindString, "f": slog.KindFloat64,
	}
	if len(got) != len(want) {
		t.Fatalf("got %d attributes, want %d", len(got), len(want))
	}
	for _, a := range got {
		if a.Value.Kind() != want[a.Key] {
			t.Errorf("%s: kind %v, want %v", a.Key, a.Value.Kind(), want[a.Key])
		}
		if want[a.Key] == slog.KindString && a.Value.String() != "[REDACTED:card]" {
			t.Errorf("%s: got %q, want [REDACTED:card]", a.Key, a.Value.String())
		}
	}
}
