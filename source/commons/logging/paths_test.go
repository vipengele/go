package logging

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/netip"
	"net/url"
	"reflect"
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

// cred hides its exported Password in its String.
type cred struct{ User, Password string }

func (cred) String() string { return "Cred{***}" }

// formattedCred hides its Password in its Format.
type formattedCred struct{ Password string }

func (formattedCred) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "Cred{***}") }

// marshaledCred hides its Password in its String, not in its MarshalJSON.
type marshaledCred struct{ Password string }

func (marshaledCred) String() string { return "Cred{***}" }

func (c marshaledCred) MarshalJSON() ([]byte, error) {
	return []byte(`{"password":"` + c.Password + `"}`), nil
}

type secret string

func (secret) String() string { return "***" }

// loginError hides its Password in its Error.
type loginError struct{ Password string }

func (loginError) Error() string { return "***" }

// chart prints the field its JSON form names.
type chart struct {
	Name string `json:"name"`
}

func (c chart) String() string { return "chart of " + c.Name }

// hiddenStruct and hiddenString keep their secret out of their JSON form by MarshalJSON.
type hiddenStruct struct{ Password string }

func (hiddenStruct) MarshalJSON() ([]byte, error) { return []byte(`{}`), nil }

type hiddenString string

func (hiddenString) MarshalJSON() ([]byte, error) { return []byte(`""`), nil }

type appended struct{ Password string }

func (appended) AppendText(b []byte) ([]byte, error) { return b, nil }

// vacant reports itself zero when it holds a Password.
type vacant struct{ Password string }

func (v vacant) IsZero() bool { return v.Password != "" }

// ratio is a float that formats as a name.
type ratio float64

func (ratio) String() string { return "half" }

// codedError has a JSON form beside its Error.
type codedError struct{}

func (codedError) Error() string { return "denied" }

func (codedError) MarshalJSON() ([]byte, error) { return []byte(`{"code":7}`), nil }

// noteText marshals as its Text and prints as another.
type noteText struct{ Text string }

func (noteText) String() string { return "a note" }

func (n noteText) MarshalText() ([]byte, error) { return []byte(n.Text), nil }

// sealed keeps a Stringer out of its JSON form by MarshalJSON.
type sealed struct{ Secret secret }

func (sealed) MarshalJSON() ([]byte, error) { return []byte(`{}`), nil }

// Loop embeds its own type.
type Loop struct {
	*Loop
	S secret
}

// ring holds itself through a pointer.
type ring struct{ Next *ring }

type Account struct{ Password string }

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
	type zeroable struct {
		S secret
		V interface{ IsZero() bool } `json:",omitzero"`
	}
	cycle := &ring{}
	cycle.Next = cycle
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
			"String keeps a field out under an unrelated path Rule", name,
			attrs("v", cred{"u", "hunter2"}, "p", &cred{"u", "hunter2"}),
			`msg=m v=Cred{***} p=Cred{***}`,
			`{"msg":"m","v":{"User":"u","Password":"hunter2"},"p":{"User":"u","Password":"hunter2"}}`,
		},
		{
			"Format and String beside MarshalJSON keep a field out", name,
			attrs("f", formattedCred{"hunter2"}, "j", marshaledCred{"hunter2"}),
			`msg=m f=Cred{***} j=Cred{***}`,
			`{"msg":"m","f":{"Password":"hunter2"},"j":{"password":"hunter2"}}`,
		},
		{
			"a nested String keeps a value out", name,
			attrs("v", struct{ Secret secret }{"hunter2"}, "k", map[secret]int{"hunter2": 1}),
			`msg=m v={Secret:***} k=map[***:1]`,
			`{"msg":"m","v":{"Secret":"hunter2"},"k":{"hunter2":1}}`,
		},
		{
			"a nested Error keeps a value out", name,
			attrs("v", struct{ Err error }{loginError{"hunter2"}}, "p", []error{&loginError{"hunter2"}}),
			`msg=m v={Err:***} p=[***]`,
			`{"msg":"m","v":{"Err":{"Password":"hunter2"}},"p":[{"Password":"hunter2"}]}`,
		},
		{
			"a numeric String leaves a struct as JSON", name,
			attrs("v", struct {
				Wait  time.Duration
				Grade level
			}{time.Second, 1}),
			`msg=m v="{\"Wait\":1000000000,\"Grade\":1}"`,
			`{"msg":"m","v":{"Wait":1000000000,"Grade":1}}`,
		},
		{
			"String printing a field a path Rule names", name, attrs("patient", chart{"Ada"}),
			`msg=m patient=[REDACTED]`,
			`{"msg":"m","patient":{"name":"[REDACTED:name]"}}`,
		},
		{
			"a raw message is read as JSON", name,
			attrs("patient", json.RawMessage(`{"name":"Ada"}`), "v", struct {
				Patient json.RawMessage `json:"patient"`
			}{json.RawMessage(`{"name":"Ada"}`)}),
			`msg=m patient="{\"name\":\"[REDACTED:name]\"}" v="{\"patient\":{\"name\":\"[REDACTED:name]\"}}"`,
			`{"msg":"m","patient":{"name":"[REDACTED:name]"},"v":{"patient":{"name":"[REDACTED:name]"}}}`,
		},
		{
			"claimed Stringer", pathRule("$.v", redaction.Mask("name")), attrs("v", cred{"u", "hunter2"}),
			`msg=m v=[REDACTED:name]`,
			`{"msg":"m","v":"[REDACTED:name]"}`,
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
		{
			"a field tagged out of JSON beside a Stringer", name,
			attrs("v", struct {
				Grade    secret
				Password string `json:"-"`
			}{"x", "hunter2"}),
			`msg=m v=[REDACTED]`,
			`{"msg":"m","v":{"Grade":"x"}}`,
		},
		{
			"an unexported field beside an error", name,
			attrs("v", struct {
				Err      error
				password string
			}{errors.New("failed"), "hunter2"}),
			`msg=m v=[REDACTED]`,
			`{"msg":"m","v":{"Err":{}}}`,
		},
		{
			"an unexported field beside a time", name,
			attrs("v", struct {
				At       time.Time
				password string
			}{time.Unix(0, 0).UTC(), "hunter2"}),
			`msg=m v=[REDACTED]`,
			`{"msg":"m","v":{"At":"1970-01-01T00:00:00Z"}}`,
		},
		{
			"a struct hiding itself beside a Stringer", name,
			attrs("v", struct {
				S secret
				H hiddenStruct
			}{"x", hiddenStruct{"hunter2"}}),
			`msg=m v=[REDACTED]`,
			`{"msg":"m","v":{"S":"x","H":{}}}`,
		},
		{
			"a string hiding itself beside a Stringer", name,
			attrs("v", struct {
				S secret
				H hiddenString
			}{"x", "hunter2"}),
			`msg=m v=[REDACTED]`,
			`{"msg":"m","v":{"S":"x","H":""}}`,
		},
		{
			"a value appending its own text beside a Stringer", name,
			attrs("v", struct {
				S secret
				A appended
			}{"x", appended{"hunter2"}}),
			`msg=m v=[REDACTED]`,
			`{"msg":"m","v":{"S":"x","A":""}}`,
		},
		{
			"a field dropped as zero beside a Stringer", name,
			attrs("v", struct {
				S secret
				V vacant `json:",omitzero"`
			}{"x", vacant{"hunter2"}}),
			`msg=m v=[REDACTED]`,
			`{"msg":"m","v":{"S":"x"}}`,
		},
		{
			"a shadowed embedded field", name,
			attrs("v", struct {
				Account
				S        secret
				Password string
			}{Account{"hunter2"}, "x", ""}),
			`msg=m v=[REDACTED]`,
			`{"msg":"m","v":{"S":"x","Password":""}}`,
		},
		{
			"a URL with a password", name,
			attrs("v", &url.URL{Scheme: "https", User: url.UserPassword("u", "hunter2"), Host: "h"},
				"w", []any{url.URL{Scheme: "https", User: url.UserPassword("u", "hunter2"), Host: "h"}}),
			`msg=m v=[REDACTED] w=[REDACTED]`,
			`{"msg":"m","v":{"Scheme":"https","Opaque":"","User":{},"Host":"h","Path":"","Fragment":"","RawQuery":"","RawPath":"","RawFragment":"","ForceQuery":false,"OmitHost":false},"w":[{"Scheme":"https","Opaque":"","User":{},"Host":"h","Path":"","Fragment":"","RawQuery":"","RawPath":"","RawFragment":"","ForceQuery":false,"OmitHost":false}]}`,
		},
		{
			"a URL without userinfo keeps its String", name,
			attrs("v", &url.URL{Scheme: "https", Host: "h"}),
			`msg=m v=https://h`,
			`{"msg":"m","v":{"Scheme":"https","Opaque":"","User":null,"Host":"h","Path":"","Fragment":"","RawQuery":"","RawPath":"","RawFragment":"","ForceQuery":false,"OmitHost":false}}`,
		},
		{
			"a struct hiding nothing keeps its form", name,
			attrs("v", struct {
				Err error
				At  time.Time
			}{errors.New("failed"), time.Unix(0, 0).UTC()}),
			`msg=m v="{Err:failed At:1970-01-01 00:00:00 +0000 UTC}"`,
			`{"msg":"m","v":{"Err":{},"At":"1970-01-01T00:00:00Z"}}`,
		},
		{
			"an error with a JSON form", name, attrs("v", codedError{}),
			`msg=m v=denied`,
			`{"msg":"m","v":{"code":7}}`,
		},
		{
			"claimed values with a text form take the Strategy", pathRule("$.v", redaction.Mask("name")),
			attrs("v", netip.MustParseAddr("::1"), "v", noteText{"Ada!"}),
			`msg=m v=*** v=****`,
			`{"msg":"m","v":"***","v":"****"}`,
		},
		{
			"a value with only a JSON form is written in it", name,
			attrs("v", hiddenString("hunter2"), "w", sealed{"hunter2"}, "n", nil),
			`msg=m v="" w="{}" n=<nil>`,
			`{"msg":"m","v":"","w":{},"n":null}`,
		},
		{
			"a float that formats itself", name, attrs("v", ratio(0.5), "w", struct{ R ratio }{0.5}),
			`msg=m v=half w="{\"R\":0.5}"`,
			`{"msg":"m","v":0.5,"w":{"R":0.5}}`,
		},
		{
			"a byte array holding a secret", name.HTTP(), attrs("v", struct{ B [10]byte }{[10]byte([]byte("Bearer abc"))}),
			`msg=m v="{\"B\":\"Bearer [REDACTED:credential]\"}"`,
			`{"msg":"m","v":{"B":"Bearer [REDACTED:credential]"}}`,
		},
		{
			"a value nested too deep to judge", name,
			attrs("v", json.RawMessage(strings.Repeat("[", 10000)+strings.Repeat("]", 10000))),
			`msg=m v=[REDACTED]`,
			`{"msg":"m","v":"[REDACTED]"}`,
		},
		{
			"a value holding itself", name, attrs("v", cycle),
			`msg=m v=[REDACTED]`,
			`{"msg":"m","v":"[REDACTED]"}`,
		},
		{
			"a nil beside a Stringer keeps its form", name, attrs("v", []any{secret("x"), nil}),
			`msg=m v="[*** <nil>]"`,
			`{"msg":"m","v":["x",null]}`,
		},
		{
			"a map value hiding itself beside a Stringer", name,
			attrs("v", map[string]any{"h": hiddenStruct{"hunter2"}, "s": secret("x")}),
			`msg=m v=[REDACTED]`,
			`{"msg":"m","v":{"h":{},"s":"x"}}`,
		},
		{
			"a type embedding itself beside a Stringer", name, attrs("v", Loop{S: "x"}),
			`msg=m v=[REDACTED]`,
			`{"msg":"m","v":{"S":"x"}}`,
		},
		{
			"an interface field dropped as zero beside a Stringer", name,
			attrs("v", zeroable{"x", vacant{"hunter2"}}, "w", zeroable{"x", (*vacant)(nil)}),
			`msg=m v=[REDACTED] w="{S:*** V:<nil>}"`,
			`{"msg":"m","v":{"S":"x"},"w":{"S":"x"}}`,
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

func TestHidesFromJSONEndsOnAValueHoldingItself(t *testing.T) {
	v := &ring{}
	v.Next = v
	if hidesFromJSON(reflect.ValueOf(v)) {
		t.Error("hidesFromJSON() = true for a value whose every field is in its JSON form")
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

func TestPathRulesStartAtTheLoggerRoot(t *testing.T) {
	for expr, redacted := range map[string]bool{"$.patient.name": true, "$.visit.patient.name": false} {
		var buf bytes.Buffer
		next := slog.NewJSONHandler(&buf, nil).WithGroup("visit")
		Wrap(next, HandlerOptions{Format: FormatJSON, Redaction: pathRule(expr, redaction.Marker("name"))}).
			WithGroup("patient").InfoContext(t.Context(), "m", "name", "Ada")
		if out := buf.String(); strings.Contains(out, "Ada") == redacted {
			t.Errorf("%s wrote %q", expr, out)
		}
	}
}

// TestHandlerThenWriterRedactAsOnePass checks that a record both layers of a Logger redact is the
// record redacted once, as a JSON body is.
func TestHandlerThenWriterRedactAsOnePass(t *testing.T) {
	use := func(l *Logger) {
		l = l.With("cookie", []string{"a=1", "b=2"})
		l.InfoContext(t.Context(), "Ada called", "auth", map[string]any{"cookie": "c=1"}, "n", 7)
		l.WithGroup("patient").With("name", "Ada").InfoContext(t.Context(), "m", "home", person{Name: "Eve", Age: 7})
	}
	write := func(red redaction.Redaction, format Format) string {
		var buf bytes.Buffer
		l, err := New(Options{Format: format, Writer: &buf, Redaction: red})
		if err != nil {
			t.Fatal(err)
		}
		use(l)
		return buf.String()
	}
	// The time of a record differs between runs.
	fixed := pathRule("$.time", redaction.Marker("time"))
	cookie := pathRule("$.auth.cookie", redaction.Mask("path"))
	for name, red := range map[string]redaction.Redaction{
		"node":             pathRule("$*.name", redaction.Partial("name")),
		"claimed group":    pathRule("$.patient", redaction.Marker("")),
		"masked group":     pathRule("$.patient", redaction.Mask("name")),
		"message":          pathRule("$.msg", redaction.Mask("msg")),
		"path before name": cookie.HTTP(),
		"name before path": redaction.NewRedaction().HTTP().With(cookie),
		"level and root":   pathRule("$.level", redaction.Marker("level")).With(pathRule("$", redaction.Marker("root"))),
	} {
		t.Run(name, func(t *testing.T) {
			red := fixed.With(red)
			r := redaction.New(red)
			var want strings.Builder
			for line := range strings.Lines(write(redaction.NewRedaction(), FormatJSON)) {
				clean, _, err := r.JSONBytes([]byte(line))
				if err != nil {
					t.Fatal(err)
				}
				want.Write(clean)
			}
			if got := write(red, FormatJSON); got != want.String() {
				t.Errorf("both layers wrote\n%s\none pass gives\n%s", got, want.String())
			}
			for _, format := range []Format{FormatText, FormatJSON} {
				once := write(red, format)
				var again bytes.Buffer
				if _, err := redaction.NewWriter(&again, r).Write([]byte(once)); err != nil {
					t.Fatal(err)
				}
				if again.String() != once {
					t.Errorf("%s redacted again\n%s\nredacted once\n%s", format, again.String(), once)
				}
			}
		})
	}
}

func TestWriterAppliesPathRulesToRawLines(t *testing.T) {
	var buf bytes.Buffer
	l, err := New(Options{Writer: &buf, Redaction: pathRule("$.patient.name", redaction.Marker("name"))})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Writer().Write([]byte(`{"patient":{"name":"Ada"}}` + "\n")); err != nil {
		t.Fatal(err)
	}
	if got, want := buf.String(), `{"patient":{"name":"[REDACTED:name]"}}`+"\n"; got != want {
		t.Errorf("wrote %q, want %q", got, want)
	}
}

// TestUnclaimedScalarAttrBuildsNoDocument pins that judging an attribute no Rule claims costs only
// the match of its key path. A JSON document built and decoded per attribute costs many times the
// bound.
func TestUnclaimedScalarAttrBuildsNoDocument(t *testing.T) {
	r := newRedactor(pathRule("$*.patient.name", redaction.Marker("name")))
	path, a := []string{"visit", "patient"}, slog.Int("age", 36)
	allocs := testing.AllocsPerRun(100, func() {
		if _, done := r.pathAttr(path, a, FormatJSON); done {
			t.Fatal("pathAttr claimed an attribute no Rule names")
		}
	})
	if allocs > 10 {
		t.Errorf("pathAttr allocates %v times for an unclaimed scalar, want at most 10", allocs)
	}
}
