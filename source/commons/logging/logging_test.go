package logging_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"

	"go.vipengele.org/commons/logging"
	"go.vipengele.org/commons/logging/logtest"
	"go.vipengele.org/commons/redaction"
)

// restoreDefault puts back the slog default when t ends.
func restoreDefault(t *testing.T) {
	t.Helper()
	prev := slog.Default()
	t.Cleanup(func() { slog.SetDefault(prev) })
}

// noTime drops the time attribute, so two outputs compare byte for byte.
func noTime(groups []string, a slog.Attr) slog.Attr {
	if len(groups) == 0 && a.Key == slog.TimeKey {
		return slog.Attr{}
	}
	return a
}

func newLogger(t *testing.T, opts logging.Options) *logging.Logger {
	t.Helper()
	l, err := logging.New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return l
}

func assertNoSecret(t *testing.T, out string) {
	t.Helper()
	for _, secret := range []string{"abc123", "session=abc"} {
		if strings.Contains(out, secret) {
			t.Errorf("output holds %q:\n%s", secret, out)
		}
	}
}

func TestFormatString(t *testing.T) {
	for f, want := range map[logging.Format]string{logging.FormatText: "text", logging.FormatJSON: "json", 7: "unknown"} {
		if got := f.String(); got != want {
			t.Errorf("Format(%d).String() = %q, want %q", int(f), got, want)
		}
	}
}

func TestNewWritesAtLevelInFormat(t *testing.T) {
	tests := []struct {
		name   string
		format logging.Format
		level  slog.Level
		want   []string
		absent []string
	}{
		{"text info", logging.FormatText, slog.LevelInfo, []string{"level=INFO", "msg=shown", "k=v"}, []string{"hidden"}},
		{"json error", logging.FormatJSON, slog.LevelError, []string{`"level":"ERROR"`, `"msg":"failed"`}, []string{"shown", "hidden"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			l := newLogger(t, logging.Options{Level: tt.level, Format: tt.format, Writer: &out})
			l.DebugContext(t.Context(), "hidden")
			l.InfoContext(t.Context(), "shown", "k", "v")
			l.ErrorContext(t.Context(), "failed")
			for _, want := range tt.want {
				if !strings.Contains(out.String(), want) {
					t.Errorf("output lacks %q:\n%s", want, out.String())
				}
			}
			for _, absent := range tt.absent {
				if strings.Contains(out.String(), absent) {
					t.Errorf("output holds %q:\n%s", absent, out.String())
				}
			}
		})
	}
}

func TestNewRefusesAnUnknownFormat(t *testing.T) {
	if _, err := logging.New(logging.Options{Format: 7}); err == nil {
		t.Fatal("New accepted format 7")
	}
}

func TestNewWithTheZeroRedactionRedactsNothing(t *testing.T) {
	var out bytes.Buffer
	l := newLogger(t, logging.Options{Writer: &out})
	l.InfoContext(t.Context(), "ssn 123-45-6789", "Authorization", "Bearer abc123")
	if _, err := fmt.Fprintln(l.Writer(), "raw Cookie: session=abc"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"123-45-6789", "Bearer abc123", "raw Cookie: session=abc"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
}

func TestNewRedactsRecordsAndWriter(t *testing.T) {
	var out bytes.Buffer
	l := newLogger(t, logging.Options{Writer: &out, Redaction: redaction.NewRedaction().HTTP().Prefixes("ghp_")})
	l.InfoContext(t.Context(), "token ghp_abc123", "Authorization", "Bearer abc123")
	l.With("Cookie", "session=abc").WithGroup("g").WarnContext(t.Context(), "m", "t", "ghp_abc123")
	l.LogAttrs(context.Background(), slog.LevelError, "m", slog.String("authorization", "abc123"))
	if _, err := fmt.Fprintln(l.Writer(), "raw Cookie: session=abc"); err != nil {
		t.Fatal(err)
	}
	assertNoSecret(t, out.String())
	if !strings.Contains(out.String(), "raw Cookie: [REDACTED:credential]") {
		t.Errorf("raw line not redacted:\n%s", out.String())
	}
}

func TestEveryLevelMethodWrites(t *testing.T) {
	var out bytes.Buffer
	l := newLogger(t, logging.Options{Level: slog.LevelDebug, Writer: &out})
	ctx := context.Background()
	l.DebugContext(ctx, "m1")
	l.InfoContext(ctx, "m2")
	l.WarnContext(ctx, "m3")
	l.ErrorContext(ctx, "m4")
	l.Log(ctx, slog.LevelInfo, "m5")
	l.LogAttrs(ctx, slog.LevelInfo, "m6")
	//nolint:staticcheck // A nil context is accepted as slog accepts it.
	l.Log(nil, slog.LevelInfo, "m7")
	//nolint:staticcheck // A nil context is accepted as slog accepts it.
	l.InfoContext(nil, "m8")
	for i := 1; i <= 8; i++ {
		if want := fmt.Sprintf("msg=m%d\n", i); !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
}

func TestRecordSourceIsTheCaller(t *testing.T) {
	rec := logtest.New()
	l := logging.Wrap(slog.DiscardHandler, logging.HandlerOptions{Downstream: []slog.Handler{&sourceHandler{rec: rec}}})
	_, _, line, _ := runtime.Caller(0)
	l.InfoContext(t.Context(), "here")
	l.LogAttrs(context.Background(), slog.LevelInfo, "there")
	got := rec.Records()
	if len(got) != 2 {
		t.Fatalf("records = %+v, want 2", got)
	}
	for i, r := range got {
		if want := int64(line + 1 + i); r.Attrs["line"] != want {
			t.Errorf("record %d line = %v, want %d", i, r.Attrs["line"], want)
		}
	}
}

// sourceHandler records each record with the line of its source as the attribute "line".
type sourceHandler struct{ rec *logtest.Recorder }

func (h *sourceHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *sourceHandler) Handle(ctx context.Context, r slog.Record) error {
	r.AddAttrs(slog.Int("line", r.Source().Line))
	return h.rec.Handle(ctx, r)
}

func (h *sourceHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *sourceHandler) WithGroup(string) slog.Handler      { return h }

func TestWrapRedactsBeforeTheHandler(t *testing.T) {
	rec := logtest.New()
	l := logging.Wrap(rec, logging.HandlerOptions{Format: logging.FormatJSON, Redaction: redaction.NewRedaction().HTTP()})
	if l.Writer() != nil {
		t.Error("Writer() of a wrapped handler is not nil")
	}
	l.With("Authorization", "Bearer abc123").InfoContext(t.Context(), "m", "k", "Bearer abc123")
	rec.RequireRecord(t, slog.LevelInfo, "m", map[string]any{"Authorization": "[REDACTED:credential]", "k": "Bearer [REDACTED:credential]"})
}

type typedError struct{ code int }

func (e *typedError) Error() string { return fmt.Sprintf("typed failure %d", e.code) }

func TestWrapWithNoRuleKeepsTheTypeOfAnError(t *testing.T) {
	rec := logtest.New()
	logging.Wrap(rec, logging.HandlerOptions{}).InfoContext(t.Context(), "m", slog.Any("err", &typedError{code: 7}))
	got := rec.Records()[0].Attrs["err"]
	err, ok := got.(error)
	var te *typedError
	if !ok || !errors.As(err, &te) || te.code != 7 {
		t.Errorf("err = %#v, want the *typedError", got)
	}
}

func TestWrapWithARuleDeliversAnErrorAsText(t *testing.T) {
	rec := logtest.New()
	logging.Wrap(rec, logging.HandlerOptions{Redaction: redaction.NewRedaction().HTTP()}).InfoContext(t.Context(), "m", slog.Any("err", &typedError{code: 7}))
	rec.RequireRecord(t, slog.LevelInfo, "m", map[string]any{"err": "typed failure 7"})
}

func TestHandlerRedactsUnderAPlainSlogLogger(t *testing.T) {
	rec := logtest.New()
	slog.New(logging.Wrap(rec, logging.HandlerOptions{Redaction: redaction.NewRedaction().HTTP()}).Handler()).Info("m", "Cookie", "session=abc")
	rec.RequireRecord(t, slog.LevelInfo, "m", map[string]any{"Cookie": "[REDACTED:credential]"})
}

func TestDownstreamReceivesRedactedRecords(t *testing.T) {
	var out bytes.Buffer
	given := logtest.New()
	l := newLogger(t, logging.Options{Writer: &out, Downstream: []slog.Handler{given}, Redaction: redaction.NewRedaction().HTTP()})
	child := l.With("Cookie", "session=abc").WithGroup("http")

	added := logtest.New()
	l.AddDownstream(added)
	child.InfoContext(t.Context(), "served", "Authorization", "Bearer abc123", "status", 200)

	want := map[string]any{"Cookie": "[REDACTED:credential]", "http.Authorization": "[REDACTED:credential]", "http.status": int64(200)}
	given.RequireRecord(t, slog.LevelInfo, "served", want)
	added.RequireRecord(t, slog.LevelInfo, "served", want)
	if !strings.Contains(out.String(), "msg=served") {
		t.Errorf("destination lacks the record:\n%s", out.String())
	}
}

func TestHasDownstream(t *testing.T) {
	given := newLogger(t, logging.Options{Writer: &bytes.Buffer{}, Downstream: []slog.Handler{logtest.New()}})
	if !given.HasDownstream() {
		t.Error("HasDownstream is false for a Logger built with a downstream handler")
	}
	l := newLogger(t, logging.Options{Writer: &bytes.Buffer{}})
	child := l.With("k", "v")
	if l.HasDownstream() || child.HasDownstream() {
		t.Error("HasDownstream is true with no downstream handler")
	}
	child.AddDownstream(logtest.New())
	if !l.HasDownstream() || !child.HasDownstream() {
		t.Error("HasDownstream is false after a derived Logger added a downstream handler")
	}
}

func TestDownstreamDecidesItsOwnLevel(t *testing.T) {
	var out bytes.Buffer
	l := newLogger(t, logging.Options{Writer: &out, Level: slog.LevelError})
	if l.Enabled(context.Background(), slog.LevelDebug) {
		t.Error("Enabled(debug) with no downstream handler")
	}
	rec := logtest.New()
	l.AddDownstream(rec)
	if !l.Enabled(context.Background(), slog.LevelDebug) {
		t.Error("Enabled(debug) is false with a downstream handler enabled for it")
	}
	l.DebugContext(t.Context(), "detail")
	rec.RequireRecord(t, slog.LevelDebug, "detail", nil)
	if out.Len() != 0 {
		t.Errorf("destination below its level got:\n%s", out.String())
	}
}

func TestAddDownstreamWhileLogging(t *testing.T) {
	var out syncBuffer
	l := newLogger(t, logging.Options{Writer: &out, Redaction: redaction.NewRedaction().HTTP()})
	child := l.With("k", "v")
	const n = 8
	recs := make([]*logtest.Recorder, n)
	var wg sync.WaitGroup
	for i := range n {
		recs[i] = logtest.New()
		wg.Go(func() { l.AddDownstream(recs[i]) })
		wg.Go(func() {
			for range 20 {
				child.InfoContext(t.Context(), "m", "Authorization", "abc123")
			}
		})
	}
	wg.Wait()
	child.InfoContext(t.Context(), "last", "Authorization", "abc123")
	for _, rec := range recs {
		rec.RequireRecord(t, slog.LevelInfo, "last", map[string]any{"k": "v", "Authorization": "[REDACTED:credential]"})
		for _, r := range rec.Records() {
			if r.Attrs["Authorization"] != "[REDACTED:credential]" {
				t.Errorf("downstream got %+v", r)
			}
		}
	}
	assertNoSecret(t, out.String())
}

// syncBuffer is a bytes.Buffer safe for concurrent use.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// errValue is a value whose JSON and text forms hold secrets.
type errValue struct {
	Header map[string][]string
	Body   []byte
	Raw    [6]byte
}

func TestRedactingTwiceEqualsOnce(t *testing.T) {
	red := redaction.NewRedaction().HTTP().Prefixes("ghp_").Keys("X-Api-Key")
	value := errValue{
		Header: map[string][]string{"Authorization": {"Bearer abc123"}, "Accept": {"*/*"}},
		Body:   []byte("token ghp_abc123"),
		Raw:    [6]byte{'C', 'o', 'o', 'k', 'i', 'e'},
	}
	write := func(l *logging.Logger) {
		l.With("X-Api-Key", "abc123").WithGroup("g").InfoContext(t.Context(), "token ghp_abc123",
			"v", value, "s", `{"Cookie":"session=abc","n":1}`, "b", []byte("Basic abc123"), "e", fmt.Errorf("ghp_abc123"))
	}
	for _, format := range []logging.Format{logging.FormatText, logging.FormatJSON} {
		t.Run(format.String(), func(t *testing.T) {
			handler := func(b *bytes.Buffer) slog.Handler {
				opts := &slog.HandlerOptions{ReplaceAttr: noTime}
				if format == logging.FormatJSON {
					return slog.NewJSONHandler(b, opts)
				}
				return slog.NewTextHandler(b, opts)
			}
			var once, twice bytes.Buffer
			write(logging.Wrap(handler(&once), logging.HandlerOptions{Format: format, Redaction: red}))
			inner := logging.Wrap(handler(&twice), logging.HandlerOptions{Format: format, Redaction: red})
			write(logging.Wrap(inner.Handler(), logging.HandlerOptions{Format: format, Redaction: red}))
			if once.String() != twice.String() {
				t.Errorf("redacted twice:\n%s\nredacted once:\n%s", twice.String(), once.String())
			}
			assertNoSecret(t, once.String())
		})
	}
}

// Tests that touch the slog default do not run in parallel, as the default is process-wide.

func TestDefaultWritesThroughTheCurrentSlogDefaultRedactingNothing(t *testing.T) {
	restoreDefault(t)
	l := logging.Default().With("Cookie", "session=abc").WithGroup("g")
	if l.Writer() != nil {
		t.Error("Default().Writer() is not nil")
	}

	first := logtest.New()
	slog.SetDefault(slog.New(first))
	l.InfoContext(t.Context(), "one", "k", "Bearer abc123")
	first.RequireRecord(t, slog.LevelInfo, "one", map[string]any{"Cookie": "session=abc", "g.k": "Bearer abc123"})

	second := logtest.New()
	slog.SetDefault(slog.New(second))
	l.InfoContext(t.Context(), "two")
	second.RequireRecord(t, slog.LevelInfo, "two", map[string]any{"Cookie": "session=abc"})
	if len(first.Records()) != 1 {
		t.Errorf("the replaced default got %d records, want 1", len(first.Records()))
	}
}

func TestFollowsDefaultOfALoggerThatWritesThroughTheSlogDefault(t *testing.T) {
	d := logging.Default()
	// The tests that set the slog default put it back, so this is slog's initial handler.
	initial := logging.Wrap(slog.Default().Handler(), logging.HandlerOptions{})
	for name, c := range map[string]struct {
		logger *logging.Logger
		want   bool
	}{
		"default":                  {d, true},
		"derived":                  {d.With("k", "v").WithGroup("g"), true},
		"wrapping a default":       {logging.Wrap(d.With("k", "v").Handler(), logging.HandlerOptions{}).With("a", 1), true},
		"wrapping slog's initial":  {initial, true},
		"derived from the initial": {initial.With("k", "v").WithGroup("g"), true},
		"initial derived, wrapped": {logging.Wrap(slog.Default().Handler().WithAttrs([]slog.Attr{slog.Int("a", 1)}).WithGroup("g"), logging.HandlerOptions{}), true},
		"built":                    {newLogger(t, logging.Options{}).With("k", "v"), false},
		"wrapping another handler": {logging.Wrap(logtest.New(), logging.HandlerOptions{}), false},
		"discard":                  {logging.Discard(), false},
	} {
		if got := c.logger.FollowsDefault(); got != c.want {
			t.Errorf("%s: FollowsDefault = %v, want %v", name, got, c.want)
		}
	}
}

func TestRedactingWriterAppliesTheRulesOfTheLogger(t *testing.T) {
	http := logging.HandlerOptions{Redaction: redaction.NewRedaction().HTTP()}
	prefix := logging.HandlerOptions{Redaction: redaction.NewRedaction().Prefixes("ghp_")}
	const line = "Authorization: Bearer abc123\n"
	const both = "token ghp_abc123 kept\n" + line
	wrapped := logging.Wrap(logtest.New(), http)
	for name, c := range map[string]struct {
		logger *logging.Logger
		in     string
		kept   string
	}{
		"plain":   {wrapped, line, "Authorization: "},
		"derived": {wrapped.With("k", "v").WithGroup("g"), line, "Authorization: "},
		"built":   {newLogger(t, logging.Options{Writer: io.Discard, Redaction: http.Redaction}), line, "Authorization: "},
		"nested":  {logging.Wrap(wrapped.With("k", "v").Handler(), prefix).WithGroup("g"), both, " kept\n"},
		"nested under no rules": {
			logging.Wrap(logging.Wrap(wrapped.Handler(), prefix).Handler(), logging.HandlerOptions{}), both, " kept\n",
		},
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			if n, err := io.WriteString(c.logger.RedactingWriter(&out), c.in); n != len(c.in) || err != nil {
				t.Errorf("Write = %d, %v, want %d, nil", n, err, len(c.in))
			}
			assertNoSecret(t, out.String())
			if got := out.String(); !strings.Contains(got, c.kept) || !strings.Contains(got, "[REDACTED") {
				t.Errorf("output = %q, want %q and a marker", got, c.kept)
			}
		})
	}
}

func TestRedactingWriterOfALoggerWithNoRulesWritesLinesAsGiven(t *testing.T) {
	const line = "Authorization: Bearer abc123 \x00\xff\n"
	for name, l := range map[string]*logging.Logger{
		"wrapping": logging.Wrap(logtest.New(), logging.HandlerOptions{}),
		"default":  logging.Default(),
	} {
		var out bytes.Buffer
		if _, err := io.WriteString(l.RedactingWriter(&out), line); err != nil || out.String() != line {
			t.Errorf("%s: wrote %q, %v, want %q", name, out.String(), err, line)
		}
	}
}

func TestDefaultOverARedactingDefault(t *testing.T) {
	restoreDefault(t)
	var out bytes.Buffer
	installed := newLogger(t, logging.Options{Format: logging.FormatJSON, Writer: &out, Redaction: redaction.NewRedaction().HTTP()})
	slog.SetDefault(slog.New(installed.Handler()))

	logging.Default().InfoContext(t.Context(), "m", "v", errValue{Header: map[string][]string{"Cookie": {"session=abc"}}}, "Authorization", "abc123")
	assertNoSecret(t, out.String())
	if !json.Valid(bytes.TrimSpace(out.Bytes())) {
		t.Errorf("output is not one JSON line:\n%s", out.String())
	}
}

// structured is a struct a JSON handler writes as an object.
type structured struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

func TestDefaultWritesASliceAndAStructAsJSONOverAJSONDefault(t *testing.T) {
	want := map[string]any{
		"list": []any{"a", "b", "c"},
		"obj":  map[string]any{"name": "n", "count": float64(2)},
		"with": []any{"x", "y"},
		"g":    map[string]any{"in": map[string]any{"name": "g", "count": float64(1)}},
	}
	tests := []struct {
		name string
		// cookie and secret are the values the default writes for Cookie and secretSlice.
		cookie, secret any
		install        func(*testing.T, *bytes.Buffer) slog.Handler
	}{
		{"a slog JSON handler", "session=abc", []any{"Bearer abc123"}, func(_ *testing.T, out *bytes.Buffer) slog.Handler {
			return slog.NewJSONHandler(out, nil)
		}},
		{"a redacting JSON logger", "[REDACTED:credential]", []any{"Bearer [REDACTED:credential]"}, func(t *testing.T, out *bytes.Buffer) slog.Handler {
			return newLogger(t, logging.Options{Format: logging.FormatJSON, Writer: out, Redaction: redaction.NewRedaction().HTTP()}).Handler()
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			restoreDefault(t)
			// The Logger is derived before the default is installed, so its attributes are
			// rendered in the form of the default at the time of the record.
			l := logging.Default().With("with", []string{"x", "y"}, "Cookie", "session=abc")
			var out bytes.Buffer
			slog.SetDefault(slog.New(tt.install(t, &out)))

			l.WithGroup("g").InfoContext(t.Context(), "m", "in", structured{Name: "g", Count: 1})
			l.InfoContext(t.Context(), "m", "list", []string{"a", "b", "c"}, "obj", structured{Name: "n", Count: 2},
				"secretSlice", []string{"Bearer abc123"})
			lines := strings.Split(strings.TrimSpace(out.String()), "\n")
			if len(lines) != 2 {
				t.Fatalf("output has %d lines, want 2:\n%s", len(lines), out.String())
			}
			got := map[string]any{}
			for _, line := range lines {
				var rec map[string]any
				if err := json.Unmarshal([]byte(line), &rec); err != nil {
					t.Fatalf("line is not JSON: %v\n%s", err, line)
				}
				for k, v := range rec {
					got[k] = v
				}
			}
			for k, w := range map[string]any{"Cookie": tt.cookie, "secretSlice": tt.secret} {
				if g := got[k]; !reflect.DeepEqual(g, w) {
					t.Errorf("%s = %#v, want %#v", k, g, w)
				}
			}
			for k, w := range want {
				if g := got[k]; !reflect.DeepEqual(g, w) {
					t.Errorf("%s = %#v, want %#v", k, g, w)
				}
			}
		})
	}
}

func TestDefaultWritesASliceInTextFormOverATextDefault(t *testing.T) {
	restoreDefault(t)
	var out bytes.Buffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))

	logging.Default().With("with", []string{"x", "y"}).InfoContext(t.Context(), "m", "list", []string{"a", "b", "c"})
	if s := out.String(); !strings.Contains(s, `with="[x y]"`) || !strings.Contains(s, `list="[a b c]"`) {
		t.Errorf("output:\n%s", s)
	}
}

func TestDefaultFollowsTheSlogDefaultLevel(t *testing.T) {
	restoreDefault(t)
	var out bytes.Buffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, &slog.HandlerOptions{Level: slog.LevelWarn})))
	l := logging.Default()
	if l.Enabled(context.Background(), slog.LevelInfo) {
		t.Error("Enabled(info) over a default at warn")
	}
	l.InfoContext(t.Context(), "hidden")
	l.WarnContext(t.Context(), "shown")
	if strings.Contains(out.String(), "hidden") || !strings.Contains(out.String(), "shown") {
		t.Errorf("output:\n%s", out.String())
	}
}

func TestDiscardWritesNothingButFeedsDownstreamRedactingNothing(t *testing.T) {
	restoreDefault(t)
	var out bytes.Buffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))

	l := logging.Discard()
	if l.Enabled(context.Background(), slog.LevelError) {
		t.Error("Discard() is enabled with no downstream handler")
	}
	l.ErrorContext(t.Context(), "dropped")
	if l.Writer() != nil {
		t.Error("Discard().Writer() is not nil")
	}

	rec := logtest.New()
	l.AddDownstream(rec)
	l.InfoContext(t.Context(), "m", "Authorization", "abc123")
	rec.RequireRecord(t, slog.LevelInfo, "m", map[string]any{"Authorization": "abc123"})
	if out.Len() != 0 {
		t.Errorf("Discard wrote to the slog default:\n%s", out.String())
	}
}

func TestHandlerWritesTheKeyMarkerWhenAContentRuleClaimsTheKeptRunes(t *testing.T) {
	red := redaction.NewRedaction().
		Add(redaction.NewRule(redaction.Name("authorization"), redaction.Partial("secret"))).
		Add(redaction.NewRule(redaction.Prefix("ghp_"), redaction.Marker("gh")))
	var out bytes.Buffer
	h := slog.NewJSONHandler(&out, &slog.HandlerOptions{ReplaceAttr: noTime})
	logging.Wrap(h, logging.HandlerOptions{Format: logging.FormatJSON, Redaction: red}).InfoContext(t.Context(), "m",
		"authorization", "ghp_"+strings.Repeat("a1B2c3", 6))
	if want := `"authorization":"[REDACTED:secret]"`; !strings.Contains(out.String(), want) {
		t.Errorf("output lacks %s:\n%s", want, out.String())
	}
}

func TestPartialRuleOverAJSONLineIsTheSameAfterTheHandlerAndTheWriter(t *testing.T) {
	red := redaction.NewRedaction().
		Add(redaction.NewRule(redaction.Name("password", "authorization", "pin"), redaction.Partial("secret"))).
		Add(redaction.NewRule(redaction.Prefix("ghp_"), redaction.Partial("token"))).
		Add(redaction.NewRule(redaction.Pattern(regexp.MustCompile(`[a-z]+@[a-z]+\.com`), nil), redaction.Partial("email")))
	write := func(w io.Writer) {
		h := slog.NewJSONHandler(w, &slog.HandlerOptions{ReplaceAttr: noTime})
		logging.Wrap(h, logging.HandlerOptions{Format: logging.FormatJSON, Redaction: red}).InfoContext(t.Context(),
			"Authorization: s3cr\"et\\value\tend",
			"detail", "token ghp_abcdefghijkl to bob@example.com",
			"password", "p\"ss\\wo\trd-<secret>\u00e9",
			"pin", 123456789,
			"authorization", []string{"abcdefghij", `x"yz\w`},
			slog.Group("g", "password", "abcdefghij"),
			"note", `{"password":"abcdefghij"}`,
		)
	}
	var once, twice bytes.Buffer
	write(&once)
	write(redaction.NewWriter(&twice, redaction.New(red)))
	if once.String() != twice.String() {
		t.Errorf("handler then writer =\n%s\nhandler alone =\n%s", twice.String(), once.String())
	}
	for _, secret := range []string{"et\\\\value", "ghp_abcdefghijkl", "bob@example.com", "wo\\trd", "123456789", "abcdefghij"} {
		if strings.Contains(once.String(), secret) {
			t.Errorf("output holds %q:\n%s", secret, once.String())
		}
	}
	for _, want := range []string{`"detail":"token ghp_ab*********l to bo***********om"`, `"pin":"12*******"`, `"g":{"password":"ab*******j"}`} {
		if !strings.Contains(once.String(), want) {
			t.Errorf("output lacks %s:\n%s", want, once.String())
		}
	}
	if !json.Valid(bytes.TrimSpace(once.Bytes())) {
		t.Errorf("output is not JSON:\n%s", once.String())
	}
}

func TestHandlerWritesTheKeyMarkerForBytesHoldingACredentialUnderAPartialKey(t *testing.T) {
	red := redaction.NewRedaction().
		Add(redaction.NewRule(redaction.Name("authorization"), redaction.Partial("secret"))).
		Add(redaction.NewRule(redaction.Prefix("tok_"), redaction.Marker("tok")))
	text := strings.Repeat("ordinary request text ", 6)[:120]
	var long [130]byte
	copy(long[:], text+"tok_ABCDEF")
	for name, v := range map[string]any{
		"long credential":  []byte(text + "tok_" + strings.Repeat("a1B2c3", 6)),
		"short credential": []byte(text + "tok_ABCDEF"),
		"byte array":       long,
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			h := slog.NewJSONHandler(&out, &slog.HandlerOptions{ReplaceAttr: noTime})
			logging.Wrap(h, logging.HandlerOptions{Format: logging.FormatJSON, Redaction: red}).InfoContext(t.Context(), "m",
				"authorization", v)
			if want := `"authorization":"[REDACTED:secret]"`; !strings.Contains(out.String(), want) {
				t.Errorf("output lacks %s:\n%s", want, out.String())
			}
		})
	}
}

// failingMarshaler fails the test when its MarshalJSON is called.
type failingMarshaler struct{ t *testing.T }

func (m failingMarshaler) MarshalJSON() ([]byte, error) {
	m.t.Error("MarshalJSON called for a value under a marker key")
	return []byte(`"value"`), nil
}

func TestHandlerWritesTheMarkerOfAMarkerKeyWithoutMarshalingTheValue(t *testing.T) {
	red := redaction.NewRedaction().Add(redaction.NewRule(redaction.Name("authorization"), redaction.Marker("secret")))
	var out bytes.Buffer
	h := slog.NewJSONHandler(&out, &slog.HandlerOptions{ReplaceAttr: noTime})
	logging.Wrap(h, logging.HandlerOptions{Format: logging.FormatJSON, Redaction: red}).InfoContext(t.Context(), "m",
		"authorization", failingMarshaler{t})
	if want := `"authorization":"[REDACTED:secret]"`; !strings.Contains(out.String(), want) {
		t.Errorf("output lacks %s:\n%s", want, out.String())
	}
}

// An attribute name or a group name holding a secret reaches the handler and a downstream handler
// with the secret replaced by its Rule's marker, as a property name inside a JSON value does, while
// a name holding none is written as it is. A group opened by WithGroup whose name is rewritten has
// the value of every attribute under it replaced by the marker "[REDACTED]", its keys redacted as
// names.
func TestHandlerRedactsSecretsInAttributeAndGroupNames(t *testing.T) {
	red := redaction.NewRedaction().
		Add(redaction.NewRule(redaction.Prefix("ghp_"), redaction.Partial("gh"))).
		Add(redaction.NewRule(redaction.Name("password"), redaction.Marker("pw")))
	var out bytes.Buffer
	down := logtest.New()
	h := slog.NewJSONHandler(&out, &slog.HandlerOptions{ReplaceAttr: noTime})
	l := logging.Wrap(h, logging.HandlerOptions{Format: logging.FormatJSON, Redaction: red, Downstream: []slog.Handler{down}})
	l.WithGroup("ghp_grp0123456").InfoContext(t.Context(), "m",
		"ghp_key0123456", "plain",
		slog.Group("ghp_inner012345", "status", 200),
		"password", "hunter2",
		"status", 201)
	want := `{"level":"INFO","msg":"m","ghp_[REDACTED:gh]":{"ghp_[REDACTED:gh]":"[REDACTED]",` +
		`"ghp_[REDACTED:gh]":"[REDACTED]","password":"[REDACTED]","status":"[REDACTED]"}}` + "\n"
	if got := out.String(); got != want {
		t.Errorf("handler wrote\n%s\nwant\n%s", got, want)
	}
	if strings.Contains(out.String(), "0123456") {
		t.Errorf("output holds a name's secret:\n%s", out.String())
	}
	got := down.Records()
	if len(got) != 1 {
		t.Fatalf("downstream records = %+v, want 1", got)
	}
	wantDown := map[string]any{
		"ghp_[REDACTED:gh].ghp_[REDACTED:gh]": "[REDACTED]",
		"ghp_[REDACTED:gh].password":          "[REDACTED]",
		"ghp_[REDACTED:gh].status":            "[REDACTED]",
	}
	if !reflect.DeepEqual(got[0].Attrs, wantDown) {
		t.Errorf("downstream attributes = %#v, want %#v", got[0].Attrs, wantDown)
	}
}

// A group opened by WithGroup whose name, as written, is a key of the redactor has the value of
// every attribute under it replaced by that key's marker, as a slog.Group attribute under the key
// is replaced whole, though a content Rule rewrites the name itself and no writer or downstream
// handler can tell the group from its name. Attributes added by With under the group are replaced
// too, the members of an inline group take its place, scoped in turn, and the group's name stays
// redacted.
func TestHandlerReplacesEveryValueUnderAGroupWhoseNameIsAKey(t *testing.T) {
	red := redaction.NewRedaction().HTTP().Pattern("auth", regexp.MustCompile(`Authorization`), nil)
	logs := map[string]func(t *testing.T, down slog.Handler) (*logging.Logger, *bytes.Buffer){
		"New": func(t *testing.T, down slog.Handler) (*logging.Logger, *bytes.Buffer) {
			var out bytes.Buffer
			l, err := logging.New(logging.Options{Format: logging.FormatJSON, Writer: &out, Redaction: red,
				Downstream: []slog.Handler{down}})
			if err != nil {
				t.Fatal(err)
			}
			return l, &out
		},
		"Wrap": func(_ *testing.T, down slog.Handler) (*logging.Logger, *bytes.Buffer) {
			var out bytes.Buffer
			h := slog.NewJSONHandler(&out, &slog.HandlerOptions{ReplaceAttr: noTime})
			return logging.Wrap(h, logging.HandlerOptions{Format: logging.FormatJSON, Redaction: red,
				Downstream: []slog.Handler{down}}), &out
		},
	}
	for name, build := range logs {
		t.Run(name, func(t *testing.T) {
			down := logtest.New()
			l, out := build(t, down)
			g := l.WithGroup("Authorization")
			g.InfoContext(t.Context(), "m", "value", "opaque-cred", slog.Group("inner", "token", "opaque-inner"),
				slog.Group("", "flat", "opaque-flat"))
			g.With("scheme", "opaque-with").With(slog.Group("", "inline", "opaque-inline")).InfoContext(t.Context(), "m")
			const mk = "[REDACTED:credential]"
			for _, field := range []string{
				`"[REDACTED:auth]":{"value":"` + mk + `","inner":"` + mk + `","flat":"` + mk + `"}`,
				`"[REDACTED:auth]":{"scheme":"` + mk + `","inline":"` + mk + `"}`,
			} {
				if !strings.Contains(out.String(), field) {
					t.Errorf("output lacks %s:\n%s", field, out.String())
				}
			}
			for _, secret := range []string{"opaque-cred", "opaque-inner", "opaque-flat", "opaque-with", "opaque-inline"} {
				if strings.Contains(out.String(), secret) {
					t.Errorf("output holds %q:\n%s", secret, out.String())
				}
			}
			want := []map[string]any{
				{"[REDACTED:auth].value": mk, "[REDACTED:auth].inner": mk, "[REDACTED:auth].flat": mk},
				{"[REDACTED:auth].scheme": mk, "[REDACTED:auth].inline": mk},
			}
			got := down.Records()
			if len(got) != len(want) {
				t.Fatalf("downstream holds %d records, want %d", len(got), len(want))
			}
			for i, rec := range got {
				if !reflect.DeepEqual(rec.Attrs, want[i]) {
					t.Errorf("downstream record %d attributes = %#v, want %#v", i, rec.Attrs, want[i])
				}
			}
		})
	}
}

// A member of a group whose name is a key of the redactor keeps its key, redacted as a name: a
// token a Rule recognises takes its marker in the key, while the value takes the group's marker. A
// content Rule renames the group, so the writer cannot replace it by its name and writes each key.
func TestHandlerRedactsAMemberKeyUnderAGroupWhoseNameIsAKeyAsAName(t *testing.T) {
	red := redaction.NewRedaction().HTTP().Prefixes("ghp_").Pattern("auth", regexp.MustCompile(`Authorization`), nil)
	var out bytes.Buffer
	down := logtest.New()
	l, err := logging.New(logging.Options{Format: logging.FormatJSON, Writer: &out, Redaction: red,
		Downstream: []slog.Handler{down}})
	if err != nil {
		t.Fatal(err)
	}
	l.WithGroup("Authorization").InfoContext(t.Context(), "m", "ghp_abcdefghij", "status")
	const field = `"[REDACTED:auth]":{"ghp_[REDACTED]":"[REDACTED:credential]"}`
	if !strings.Contains(out.String(), field) || strings.Contains(out.String(), "abcdefghij") {
		t.Errorf("output lacks %s or holds the token:\n%s", field, out.String())
	}
	down.RequireRecord(t, slog.LevelInfo, "m", map[string]any{"[REDACTED:auth].ghp_[REDACTED]": "[REDACTED:credential]"})
}
