package logging_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"strings"
	"testing"

	"go.vipengele.org/commons/logging"
	"go.vipengele.org/commons/logging/logtest"
	"go.vipengele.org/commons/redaction"
)

const cleanURLError = `Get "https://h/p[redacted]": connection refused`

// urlError returns the error of a request whose URL holds a token, "s3cret".
func urlError() error {
	return &url.Error{Op: "Get", URL: "https://h/p?access_token=s3cret", Err: errors.New("connection refused")}
}

// lazyError resolves to an error.
type lazyError struct{}

func (lazyError) LogValue() slog.Value { return slog.AnyValue(urlError()) }

// jsonError is an error with a JSON form of its own.
type jsonError struct{ err error }

func (e jsonError) Error() string              { return e.err.Error() }
func (jsonError) MarshalJSON() ([]byte, error) { return []byte(`{"code":7}`), nil }

// groupError is an error that logs itself as a group.
type groupError struct{ error }

func (e groupError) LogValue() slog.Value {
	return slog.GroupValue(slog.Int("code", 7), slog.Any("cause", e.error))
}

// nilPanics is an error whose Error panics on a nil pointer.
type nilPanics struct{ text string }

func (e *nilPanics) Error() string { return e.text }

func TestErrorAttributeHoldsNoURLCredentialUnderTheHTTPPolicy(t *testing.T) {
	http := redaction.NewRedaction().HTTP()
	record := func(attrs ...slog.Attr) func(*testing.T, *logging.Logger) {
		return func(t *testing.T, l *logging.Logger) { l.LogAttrs(t.Context(), slog.LevelError, "m", attrs...) }
	}
	tests := []struct {
		name string
		red  redaction.Redaction
		log  func(*testing.T, *logging.Logger)
		want map[string]any
	}{
		{"error", http, record(slog.Any("err", urlError())), map[string]any{"err": cleanURLError}},
		{
			"wrapped", http, record(slog.Any("err", fmt.Errorf("daemon: member %q: %w", "a", urlError()))),
			map[string]any{"err": `daemon: member "a": ` + cleanURLError},
		},
		{
			"in a group", http, record(slog.Group("start", slog.Group("member", slog.Any("err", urlError())))),
			map[string]any{"start.member.err": cleanURLError},
		},
		{
			"bound with With under WithGroup", http,
			func(t *testing.T, l *logging.Logger) {
				l.WithGroup("start").With("err", urlError()).ErrorContext(t.Context(), "m")
			},
			map[string]any{"start.err": cleanURLError},
		},
		{"resolved from a LogValuer", http, record(slog.Any("err", lazyError{})), map[string]any{"err": cleanURLError}},
		{
			"that logs itself as a group", http, record(slog.Any("err", groupError{urlError()})),
			map[string]any{"err.code": int64(7), "err.cause": cleanURLError},
		},
		{"with a JSON form", http, record(slog.Any("err", jsonError{urlError()})), map[string]any{"err": "logging_test.jsonError [redacted]"}},
		{"with a path Rule", http.Add(redaction.NewRule(redaction.Path("$.name"), redaction.Marker(""))), record(slog.Any("err", urlError())), map[string]any{"err": cleanURLError}},
		{"redacted already", http, record(slog.Any("err", redaction.Error(urlError()))), map[string]any{"err": cleanURLError}},
		{
			"with another credential", http, record(slog.Any("err", fmt.Errorf("Bearer abc123: %w", urlError()))),
			map[string]any{"err": "Bearer [REDACTED:credential]: " + cleanURLError},
		},
		{
			"whose cause panics", http,
			record(slog.Any("err", fmt.Errorf("GET https://h/p?access_token=s3cret: %w", (*nilPanics)(nil)))),
			map[string]any{"err": "*errors.errorString [redacted]"},
		},
	}
	for _, tt := range tests {
		for _, format := range []logging.Format{logging.FormatText, logging.FormatJSON} {
			t.Run(tt.name+"/"+format.String(), func(t *testing.T) {
				var out bytes.Buffer
				rec := logtest.New()
				tt.log(t, newLogger(t, logging.Options{Writer: &out, Format: format, Redaction: tt.red, Downstream: []slog.Handler{rec}}))
				rec.RequireRecord(t, slog.LevelError, "m", tt.want)
				if strings.Contains(out.String(), "s3cret") {
					t.Errorf("the line holds the credential:\n%s", out.String())
				}
				for _, v := range tt.want {
					if s, ok := v.(string); ok && !strings.Contains(strings.ReplaceAll(out.String(), `\"`, `"`), s) {
						t.Errorf("the line lacks %s:\n%s", s, out.String())
					}
				}
			})
		}
	}
}

func TestErrorAttributeIsUnchangedWithoutTheHTTPPolicy(t *testing.T) {
	for name, red := range map[string]redaction.Redaction{
		"zero": redaction.NewRedaction(),
		"path": redaction.NewRedaction().Add(redaction.NewRule(redaction.Path("$.name"), redaction.Marker(""))),
		"keys": redaction.NewRedaction().Keys("password"),
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			rec := logtest.New()
			l := newLogger(t, logging.Options{Writer: &out, Redaction: red, Downstream: []slog.Handler{rec}})
			l.ErrorContext(t.Context(), "m", "err", urlError())
			if got := fmt.Sprint(rec.Records()[0].Attrs["err"]); got != urlError().Error() {
				t.Errorf("downstream err = %s, want %s", got, urlError())
			}
			if !strings.Contains(out.String(), "access_token=s3cret") {
				t.Errorf("the line changes the error:\n%s", out.String())
			}
		})
	}
}

// An error the rule leaves alone is written in the form it has without it: a JSON form of its own, and
// the handler's own text for one whose Error panics.
func TestErrorAttributeWithNoURLCredentialKeepsItsForm(t *testing.T) {
	line := func(red redaction.Redaction, format logging.Format, err error) string {
		var out bytes.Buffer
		l := newLogger(t, logging.Options{Writer: &out, Format: format, Redaction: red})
		l.ErrorContext(t.Context(), "m", "err", err)
		_, attrs, _ := strings.Cut(out.String(), "msg")
		return attrs
	}
	for name, err := range map[string]error{
		"plain": io.EOF, "with a JSON form": jsonError{io.EOF}, "typed nil that panics": (*nilPanics)(nil),
		"whose cause panics": fmt.Errorf("start: %w", (*nilPanics)(nil)),
	} {
		for _, format := range []logging.Format{logging.FormatText, logging.FormatJSON} {
			t.Run(name+"/"+format.String(), func(t *testing.T) {
				want := line(redaction.NewRedaction(), format, err)
				if got := line(redaction.NewRedaction().HTTP(), format, err); got != want {
					t.Errorf("line = %s\nwant   %s", got, want)
				}
			})
		}
	}
}
