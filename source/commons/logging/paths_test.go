package logging

import (
	"bytes"
	"errors"
	"log/slog"
	"math"
	"strings"
	"testing"
	"time"

	"go.vipengele.org/commons/redaction"
)

// pathRule returns a Redaction of one path Rule for expr.
func pathRule(expr string, st redaction.Strategy) redaction.Redaction {
	return redaction.NewRedaction().Add(redaction.NewRule(redaction.Path(expr), st))
}

type person struct {
	Name string `json:"name"`
	Age  int    `json:"age"`
}

type visit struct {
	Patient person `json:"patient"`
	Ward    string `json:"ward"`
}

// level is a number that formats as a name.
type level int

func (level) String() string { return "high" }

type panickingError struct{}

func (panickingError) Error() string { panic("blew up") }

// writeRecord returns what use writes through a redacting handler over a handler of format, without
// the time and level.
func writeRecord(red redaction.Redaction, format Format, use func(*slog.Logger)) string {
	var buf bytes.Buffer
	opts := &slog.HandlerOptions{ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
		if len(groups) == 0 && (a.Key == slog.TimeKey || a.Key == slog.LevelKey) {
			return slog.Attr{}
		}
		return a
	}}
	var next slog.Handler = slog.NewTextHandler(&buf, opts)
	if format == FormatJSON {
		next = slog.NewJSONHandler(&buf, opts)
	}
	use(slog.New(newRedactingHandler(next, newRedactor(red), format)))
	return strings.TrimSuffix(buf.String(), "\n")
}

func TestHandlerAppliesPathRules(t *testing.T) {
	marker := redaction.Marker("name")
	ada := person{Name: "Ada", Age: 36}
	name := pathRule("$*.patient.name", marker)
	attrs := func(as ...any) func(*slog.Logger) {
		return func(l *slog.Logger) { l.Info("m", as...) }
	}
	for _, tt := range []struct {
		name       string
		red        redaction.Redaction
		use        func(*slog.Logger)
		text, json string
	}{
		{
			"group", name, attrs(slog.Group("patient", "name", "Ada", "age", 36), "name", "ward 3"),
			`msg=m patient.name=[REDACTED:name] patient.age=36 name="ward 3"`,
			`{"msg":"m","patient":{"name":"[REDACTED:name]","age":36},"name":"ward 3"}`,
		},
		{
			"nested groups", name, attrs(slog.Group("visit", slog.Group("patient", "name", "Ada", "age", 36))),
			`msg=m visit.patient.name=[REDACTED:name] visit.patient.age=36`,
			`{"msg":"m","visit":{"patient":{"name":"[REDACTED:name]","age":36}}}`,
		},
		{
			"inline group adds no key", pathRule("$.patient.name", marker),
			attrs(slog.Group("patient", slog.Group("", "name", "Ada"))),
			`msg=m patient.name=[REDACTED:name]`,
			`{"msg":"m","patient":{"name":"[REDACTED:name]"}}`,
		},
		{
			"WithGroup and With", pathRule("$.visit.patient.name", marker),
			func(l *slog.Logger) {
				l.WithGroup("visit").With("ward", "3").WithGroup("patient").With("name", "Ada").Info("m", "name", "Eve", "age", 36)
			},
			`msg=m visit.ward=3 visit.patient.name=[REDACTED:name] visit.patient.name=[REDACTED:name] visit.patient.age=36`,
			`{"msg":"m","visit":{"ward":"3","patient":{"name":"[REDACTED:name]","name":"[REDACTED:name]","age":36}}}`,
		},
		{
			"a path from the root stops at the root", pathRule("$.name", marker),
			func(l *slog.Logger) { l.WithGroup("g").Info("m", "name", "n") },
			`msg=m g.name=n`,
			`{"msg":"m","g":{"name":"n"}}`,
		},
		{
			"claimed group", pathRule("$*.patient", marker), attrs(slog.Group("patient", "name", "Ada")),
			`msg=m patient=[REDACTED:name]`,
			`{"msg":"m","patient":"[REDACTED:name]"}`,
		},
		{
			"claimed WithGroup", pathRule("$.visit.patient", marker),
			func(l *slog.Logger) {
				l.WithGroup("visit").WithGroup("patient").With("name", "Ada").WithGroup("home").Info("m", "city", "Oslo")
			},
			`msg=m visit.patient.name=[REDACTED:name] visit.patient.home.city=[REDACTED:name]`,
			`{"msg":"m","visit":{"patient":{"name":"[REDACTED:name]","home":{"city":"[REDACTED:name]"}}}}`,
		},
		{
			"struct", name, attrs("patient", ada, "visit", &visit{Patient: ada, Ward: "3"}),
			`msg=m patient="{\"name\":\"[REDACTED:name]\",\"age\":36}" visit="{\"patient\":{\"name\":\"[REDACTED:name]\",\"age\":36},\"ward\":\"3\"}"`,
			`{"msg":"m","patient":{"name":"[REDACTED:name]","age":36},"visit":{"patient":{"name":"[REDACTED:name]","age":36},"ward":"3"}}`,
		},
		{
			"map and slice", name,
			attrs("visit", map[string]any{"patient": []person{ada, {Name: "Eve", Age: 7}}}),
			`msg=m visit="{\"patient\":[{\"name\":\"[REDACTED:name]\",\"age\":36},{\"name\":\"[REDACTED:name]\",\"age\":7}]}"`,
			`{"msg":"m","visit":{"patient":[{"name":"[REDACTED:name]","age":36},{"name":"[REDACTED:name]","age":7}]}}`,
		},
		{
			"claimed struct, slice and error", pathRule("$*.v", marker),
			attrs("v", ada, "v", []int{1, 2}, "v", errors.New("Ada")),
			`msg=m v=[REDACTED:name] v="[\"[REDACTED:name]\",\"[REDACTED:name]\"]" v=[REDACTED:name]`,
			`{"msg":"m","v":"[REDACTED:name]","v":["[REDACTED:name]","[REDACTED:name]"],"v":"[REDACTED:name]"}`,
		},
		{
			"claimed scalars take the Strategy", pathRule("$.v", redaction.Mask("name")),
			attrs("v", "Ada", "v", 1234, "v", 1.5, "v", uint64(7), "v", true, "v", time.Second, "v", math.Inf(1)),
			`msg=m v=*** v=**** v=*** v=* v=[REDACTED:name] v=[REDACTED:name] v=[REDACTED:name]`,
			`{"msg":"m","v":"***","v":"****","v":"***","v":"*","v":"[REDACTED:name]","v":"[REDACTED:name]","v":"[REDACTED:name]"}`,
		},
		{
			"unclaimed scalars keep their form", name,
			attrs("n", 1, "b", true, "err", errors.New("failed"), "grade", level(1), "raw", []byte("hi")),
			`msg=m n=1 b=true err=failed grade=high raw=hi`,
			`{"msg":"m","n":1,"b":true,"err":"failed","grade":1,"raw":"aGk="}`,
		},
		{
			"message", pathRule("$.msg", redaction.Mask("name")),
			func(l *slog.Logger) { l.WithGroup("g").Info("Ada", "msg", "kept") },
			`msg=*** g.msg=kept`,
			`{"msg":"***","g":{"msg":"kept"}}`,
		},
		{
			"root", pathRule("$", marker), attrs("a", "Ada", slog.Group("", "b", 1), slog.Attr{}),
			`msg=[REDACTED:name] a=[REDACTED:name] b=[REDACTED:name]`,
			`{"msg":"[REDACTED:name]","a":"[REDACTED:name]","b":"[REDACTED:name]"}`,
		},
		{
			"a value that cannot be encoded or judged", name,
			attrs("ch", map[string]any{"c": make(chan int)}, "err", panickingError{}),
			`msg=m ch=[REDACTED] err=[REDACTED]`,
			`{"msg":"m","ch":"[REDACTED]","err":"[REDACTED]"}`,
		},
		{
			"the first Rule wins", pathRule("$.auth.cookie", redaction.Mask("name")).HTTP(),
			attrs(slog.Group("auth", "cookie", "c=1"), "cookie", "c=1", "v", map[string]string{"note": "Bearer abc"}),
			`msg=m auth.cookie=*** cookie=[REDACTED:credential] v="{\"note\":\"Bearer [REDACTED:credential]\"}"`,
			`{"msg":"m","auth":{"cookie":"***"},"cookie":"[REDACTED:credential]","v":{"note":"Bearer [REDACTED:credential]"}}`,
		},
		{
			"claimed bytes holding a secret", pathRule("$.v", redaction.Partial("name")).HTTP(),
			attrs("v", []byte("Bearer abcdef")),
			`msg=m v=[REDACTED:name]`,
			`{"msg":"m","v":"[REDACTED:name]"}`,
		},
	} {
		for format, want := range map[Format]string{FormatText: tt.text, FormatJSON: tt.json} {
			t.Run(tt.name+"/"+format.String(), func(t *testing.T) {
				once := writeRecord(tt.red, format, tt.use)
				if once != want {
					t.Errorf("got\n%s\nwant\n%s", once, want)
				}
				twice := writeRecord(tt.red, format, func(l *slog.Logger) {
					tt.use(slog.New(newRedactingHandler(l.Handler(), newRedactor(tt.red), format)))
				})
				if twice != once {
					t.Errorf("redacted twice\n%s\nredacted once\n%s", twice, once)
				}
			})
		}
	}
}

func TestLoggersApplyPathRules(t *testing.T) {
	red := pathRule("$.msg", redaction.Marker("m")).With(pathRule("$.patient.name", redaction.Marker("name")))
	for _, format := range []Format{FormatText, FormatJSON} {
		var built, wrapped bytes.Buffer
		l, err := New(Options{Format: format, Writer: &built, Redaction: red})
		if err != nil {
			t.Fatal(err)
		}
		var next slog.Handler = slog.NewTextHandler(&wrapped, nil)
		if format == FormatJSON {
			next = slog.NewJSONHandler(&wrapped, nil)
		}
		l.WithGroup("patient").InfoContext(t.Context(), "Ada called", "name", "Ada")
		Wrap(next, HandlerOptions{Format: format, Redaction: red}).
			WithGroup("patient").InfoContext(t.Context(), "Ada called", "name", "Ada")
		for how, out := range map[string]string{"New": built.String(), "Wrap": wrapped.String()} {
			if strings.Contains(out, "Ada") || !strings.Contains(out, "[REDACTED:m]") || !strings.Contains(out, "[REDACTED:name]") {
				t.Errorf("%s in %s wrote %q", how, format, out)
			}
		}
	}
}

func TestFollowingHandlerAppliesPathRulesAcrossGroups(t *testing.T) {
	restore := slog.Default()
	t.Cleanup(func() { slog.SetDefault(restore) })
	var buf bytes.Buffer
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
	red := pathRule("$.visit.patient.name", redaction.Marker("name")).With(pathRule("$.visit.home", redaction.Marker("home")))
	l := slog.New(newFollowingHandler(newFanout(nil, &downstreams{}), newRedactor(red))).WithGroup("visit")
	l.WithGroup("patient").With("name", "Ada").Info("m", "name", "Eve")
	l.WithGroup("home").Info("m", "city", "Oslo")
	out := buf.String()
	if strings.Count(out, "[REDACTED:name]") != 2 || !strings.Contains(out, `"home":{"city":"[REDACTED:home]"}`) {
		t.Errorf("wrote %q", out)
	}
}
