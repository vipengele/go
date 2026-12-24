package logging_test

import (
	"bytes"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"go.vipengele.org/commons/logging"
	"go.vipengele.org/commons/redaction"
)

// exchangeRules returns the HTTP rules and a path Rule rooted at a body.
func exchangeRules() redaction.Redaction {
	return redaction.NewRedaction().HTTP().Add(redaction.NewRule(redaction.Path("$.password"), redaction.Marker("password")))
}

// logged returns the line a Logger of format and red writes for attrs, from its message on, and the
// line a JSON downstream handler writes for the same record.
func logged(t *testing.T, format logging.Format, red redaction.Redaction, attrs ...slog.Attr) (line, down string) {
	t.Helper()
	var out, downOut bytes.Buffer
	l, err := logging.New(logging.Options{Writer: &out, Format: format, Redaction: red,
		Downstream: []slog.Handler{slog.NewJSONHandler(&downOut, nil)}})
	if err != nil {
		t.Fatal(err)
	}
	l.LogAttrs(t.Context(), slog.LevelInfo, "logged", attrs...)
	return afterMessage(out.String()), afterMessage(downOut.String())
}

// afterMessage returns the attributes of line, a record with the message "logged".
func afterMessage(line string) string {
	_, attrs, _ := strings.Cut(line, "logged")
	return strings.TrimLeft(strings.TrimSpace(attrs), `", `)
}

func TestContentAndHeaders(t *testing.T) {
	after := slog.Int("after", 1)
	const jsonType = "application/json; charset=utf-8"
	body := func(mediaType, b string) slog.Attr { return logging.Content("body", mediaType, []byte(b)) }
	headers := func(name string, vs ...string) slog.Attr {
		return logging.Headers("h", http.Header{name: vs, "X-Last": {"z"}})
	}
	rules := exchangeRules()
	for name, tc := range map[string]struct {
		red        redaction.Redaction
		attr       slog.Attr
		text, json string
	}{
		"path rule rooted at the body": {rules, body(jsonType, `{"password":"hunter2","n":1}`),
			`body="{\"password\":\"[REDACTED:password]\",\"n\":1}" after=1`,
			`body":{"password":"[REDACTED:password]","n":1},"after":1}`},
		"only a path rule": {redaction.NewRedaction().Add(redaction.NewRule(redaction.Path("$.a"), redaction.Mask("a"))),
			body(jsonType, `{"a":"xyz"}`), `body="{\"a\":\"***\"}" after=1`, `body":{"a":"***"},"after":1}`},
		"path rule rooted at the record": {redaction.NewRedaction().Add(redaction.NewRule(redaction.Path("$.body.a"), redaction.Marker("a"))),
			body(jsonType, `{"a":"xyz"}`), `body="{\"a\":\"[REDACTED:a]\"}" after=1`, `body":{"a":"[REDACTED:a]"},"after":1}`},
		"key claimed": {redaction.NewRedaction().Keys("body"), body(jsonType, `{"a":"xyz"}`),
			`body=[REDACTED] after=1`, `body":"[REDACTED]","after":1}`},
		"refused type": {rules, body("text/plain", "password=hunter2"), `body_size=16 after=1`, `body_size":16,"after":1}`},
		"cut document": {rules, body(jsonType, `{"password":"hun`), `body_size=16 after=1`, `body_size":16,"after":1}`},
		"named value in body text": {rules, body(jsonType, `{"a":"Cookie: hunter2","b":2}`),
			`body_size=29 after=1`, `body":{"a":"Cookie: [REDACTED:credential]","b":2},"after":1}`},
		"content without rules": {redaction.NewRedaction(), body("text/plain", "password=hunter2"),
			`body="password=hunter2" after=1`, `body":"password=hunter2","after":1}`},
		"JSON without rules": {redaction.NewRedaction(), body(jsonType, `{"password":"hunter2"}`),
			`body="{\"password\":\"hunter2\"}" after=1`, `body":{"password":"hunter2"},"after":1}`},

		"credential header": {rules, headers("Authorization", "Bearer hunter2"),
			`h.Authorization=[REDACTED:credential] h.X-Last=z after=1`,
			`h":{"Authorization":"[REDACTED:credential]","X-Last":"z"},"after":1}`},
		"many values": {rules, headers("Accept", "a", "b"),
			`h.Accept="[\"a\",\"b\"]" h.X-Last=z after=1`, `h":{"Accept":["a","b"],"X-Last":"z"},"after":1}`},
		"token in another header": {rules, headers("X-Echo", "Bearer hunter2"),
			`h.X-Echo="Bearer [REDACTED:credential]" h.X-Last=z after=1`,
			`h":{"X-Echo":"Bearer [REDACTED:credential]","X-Last":"z"},"after":1}`},
		"named value in a header": {rules, headers("X-Echo", "Cookie: hunter2"),
			`h.X-Echo=****** h.X-Last=z after=1`,
			`h":{"X-Echo":"Cookie: [REDACTED:credential]","X-Last":"z"},"after":1}`},
		"name at the end of a header": {rules, headers("X-Echo", "Cookie:"),
			`h.X-Echo=****** h.X-Last=z after=1`, `h":{"X-Echo":"Cookie:[REDACTED:credential]","X-Last":"z"},"after":1}`},
		"scheme alone": {rules, headers("Www-Authenticate", "Bearer"),
			`h.Www-Authenticate=****** h.X-Last=z after=1`, `h":{"Www-Authenticate":"Bearer","X-Last":"z"},"after":1}`},
		"header not UTF-8": {rules, headers("X-Echo", "Bearer hunter\xff2"),
			`h.X-Echo=****** h.X-Last=z after=1`, `h":{"X-Echo":"******","X-Last":"z"},"after":1}`},
		"group claimed": {redaction.NewRedaction().Keys("h"), headers("X-Echo", "a"),
			`h=[REDACTED] after=1`, `h":"[REDACTED]","after":1}`},
		"headers without rules": {redaction.NewRedaction(), headers("Authorization", "Bearer hunter2"),
			`h.Authorization="Bearer hunter2" h.X-Last=z after=1`,
			`h":{"Authorization":"Bearer hunter2","X-Last":"z"},"after":1}`},
	} {
		t.Run(name, func(t *testing.T) {
			text, down := logged(t, logging.FormatText, tc.red, tc.attr, after)
			if text != tc.text {
				t.Errorf("text = %s\nwant   %s", text, tc.text)
			}
			if !strings.HasSuffix(name, "without rules") && strings.Contains(down, "hunter") {
				t.Errorf("downstream of text = %s", down)
			}
			line, down := logged(t, logging.FormatJSON, tc.red, tc.attr, after)
			if line != tc.json {
				t.Errorf("json = %s\nwant   %s", line, tc.json)
			}
			if down != tc.json {
				t.Errorf("downstream of json = %s\nwant   %s", down, tc.json)
			}
		})
	}
}

func TestContentInAGroupOfItsOwn(t *testing.T) {
	var out bytes.Buffer
	l := logging.Wrap(slog.NewJSONHandler(&out, nil), logging.HandlerOptions{Format: logging.FormatJSON, Redaction: exchangeRules().Keys("secret")})
	attrs := []any{logging.Content("body", "application/json", []byte(`{"password":"hunter2"}`)),
		logging.Headers("h", http.Header{"Cookie": {"hunter2"}})}

	l.With(slog.Group("g", attrs...)).InfoContext(t.Context(), "logged")
	const want = `g":{"body":{"password":"[REDACTED:password]"},"h":{"Cookie":"[REDACTED:credential]"}}}`
	if got := afterMessage(out.String()); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}

	out.Reset()
	l.WithGroup("secret").InfoContext(t.Context(), "logged", attrs...)
	if got, want := afterMessage(out.String()), `secret":{"body":"[REDACTED]","h":"[REDACTED]"}}`; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

// A Logger with no rules over a redacting slog default leaves the choice of rules to the default.
func TestContentThroughARedactingDefault(t *testing.T) {
	old := slog.Default()
	t.Cleanup(func() { slog.SetDefault(old) })
	for _, format := range []logging.Format{logging.FormatText, logging.FormatJSON} {
		var out bytes.Buffer
		app, err := logging.New(logging.Options{Writer: &out, Format: format, Redaction: exchangeRules()})
		if err != nil {
			t.Fatal(err)
		}
		slog.SetDefault(slog.New(app.Handler()))
		body := []byte(`{"password":"hunter2"}`)
		l := logging.Default().With(logging.Content("bound", "application/json", body))
		copy(body, `{"passw0rd":"hunter2"}`) // the attribute holds a copy
		l.InfoContext(t.Context(), "logged",
			logging.Content("form", "application/x-www-form-urlencoded", []byte("password=hunter2")),
			logging.Headers("h", http.Header{"Cookie": {"hunter2"}}), "after", 1)

		want := `bound="{\"password\":\"[REDACTED:password]\"}" form_size=16 h.Cookie=[REDACTED:credential] after=1`
		if format == logging.FormatJSON {
			want = `bound":{"password":"[REDACTED:password]"},"form_size":16,"h":{"Cookie":"[REDACTED:credential]"},"after":1}`
		}
		if got := afterMessage(out.String()); got != want {
			t.Errorf("%v:\ngot  %s\nwant %s", format, got, want)
		}
	}
}

// groupValuer is a slog.LogValuer that resolves to a group of its attributes.
type groupValuer []slog.Attr

func (g groupValuer) LogValue() slog.Value { return slog.GroupValue(g...) }

// A Logger with no rules writes a body and headers as given at any group depth, and a redacting slog
// default beneath one still applies its own rules to them.
func TestContentInAGroupWithoutRules(t *testing.T) {
	old := slog.Default()
	t.Cleanup(func() { slog.SetDefault(old) })
	attrs := []slog.Attr{logging.Content("body", "application/json", []byte(`{"password":"hunter2"}`)),
		logging.Headers("h", http.Header{"Cookie": {"hunter2"}})}
	group := slog.GroupAttrs("g", attrs...)
	forms := map[string]func(*logging.Logger){
		"group": func(l *logging.Logger) { l.LogAttrs(t.Context(), slog.LevelInfo, "logged", slog.Group("o", group)) },
		"With":  func(l *logging.Logger) { l.With(slog.Group("o", group)).InfoContext(t.Context(), "logged") },
		"WithGroup": func(l *logging.Logger) {
			l.WithGroup("o").With(group).InfoContext(t.Context(), "logged")
		},
		"LogValuer": func(l *logging.Logger) {
			l.InfoContext(t.Context(), "logged", "o", groupValuer{slog.Any("g", groupValuer(attrs))})
		},
	}
	for _, tc := range []struct {
		format          logging.Format
		given, redacted string
	}{
		{logging.FormatText, `o.g.body="{\"password\":\"hunter2\"}" o.g.h.Cookie=hunter2`,
			`o.g.body="{\"password\":\"[REDACTED:password]\"}" o.g.h.Cookie=[REDACTED:credential]`},
		{logging.FormatJSON, `o":{"g":{"body":{"password":"hunter2"},"h":{"Cookie":"hunter2"}}}}`,
			`o":{"g":{"body":{"password":"[REDACTED:password]"},"h":{"Cookie":"[REDACTED:credential]"}}}}`},
	} {
		for name, write := range forms {
			t.Run(tc.format.String()+"/"+name, func(t *testing.T) {
				var out bytes.Buffer
				l, err := logging.New(logging.Options{Writer: &out, Format: tc.format})
				if err != nil {
					t.Fatal(err)
				}
				write(l)
				if got := afterMessage(out.String()); got != tc.given {
					t.Errorf("no rules:\ngot  %s\nwant %s", got, tc.given)
				}

				out.Reset()
				slog.SetDefault(slog.New(l.Handler()))
				write(logging.Default())
				if got := afterMessage(out.String()); got != tc.given {
					t.Errorf("Default:\ngot  %s\nwant %s", got, tc.given)
				}

				out.Reset()
				app := logging.Wrap(newHandler(&out, tc.format), logging.HandlerOptions{Format: tc.format, Redaction: exchangeRules()})
				slog.SetDefault(slog.New(app.Handler()))
				write(logging.Default())
				if got := afterMessage(out.String()); got != tc.redacted {
					t.Errorf("redacting default:\ngot  %s\nwant %s", got, tc.redacted)
				}
			})
		}
	}
}

// newHandler returns the slog handler of format over out.
func newHandler(out *bytes.Buffer, format logging.Format) slog.Handler {
	if format == logging.FormatJSON {
		return slog.NewJSONHandler(out, nil)
	}
	return slog.NewTextHandler(out, nil)
}
