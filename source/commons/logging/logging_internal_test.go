package logging

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"

	"go.vipengele.org/commons/redaction"
)

type ctxKey struct{}

// ctxHandler records the context each Enabled and Handle call receives, and the attributes of each
// record handled.
type ctxHandler struct{ rec *ctxRecord }

type ctxRecord struct {
	enabled, handled []context.Context
	attrs            []slog.Attr
}

func (h ctxHandler) Enabled(ctx context.Context, _ slog.Level) bool {
	h.rec.enabled = append(h.rec.enabled, ctx)
	return true
}

func (h ctxHandler) Handle(ctx context.Context, r slog.Record) error {
	h.rec.handled = append(h.rec.handled, ctx)
	r.Attrs(func(a slog.Attr) bool {
		h.rec.attrs = append(h.rec.attrs, a)
		return true
	})
	return nil
}

func (h ctxHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h ctxHandler) WithGroup(string) slog.Handler      { return h }

// assertCtx checks that got is ctx itself when ctx is set, and a non-nil context otherwise.
func assertCtx(t *testing.T, what string, got, ctx context.Context) {
	t.Helper()
	switch {
	case got == nil:
		t.Errorf("%s: handler received a nil context", what)
	case ctx != nil && got.Value(ctxKey{}) != "v":
		t.Errorf("%s: handler received a context without the caller's value", what)
	}
}

func TestLoggerHandsHandlersTheCallersContext(t *testing.T) {
	var nilCtx context.Context
	withValue := context.WithValue(context.Background(), ctxKey{}, "v")
	for name, ctx := range map[string]context.Context{"nil": nilCtx, "value": withValue} {
		t.Run(name, func(t *testing.T) {
			rec := &ctxRecord{}
			l := Wrap(slog.DiscardHandler, HandlerOptions{Downstream: []slog.Handler{ctxHandler{rec}}})

			l.Enabled(ctx, slog.LevelInfo)
			l.Log(ctx, slog.LevelInfo, "m")
			l.LogAttrs(ctx, slog.LevelInfo, "m", slog.String("k", "a"), slog.Int("n", 2))

			if len(rec.enabled) == 0 || len(rec.handled) != 2 {
				t.Fatalf("got %d Enabled and %d Handle calls, want some and 2", len(rec.enabled), len(rec.handled))
			}
			for _, got := range rec.enabled {
				assertCtx(t, "Enabled", got, ctx)
			}
			for _, got := range rec.handled {
				assertCtx(t, "Handle", got, ctx)
			}
			want := []slog.Attr{slog.String("k", "a"), slog.Int("n", 2)}
			if !slices.EqualFunc(rec.attrs, want, slog.Attr.Equal) {
				t.Errorf("LogAttrs wrote %v, want %v", rec.attrs, want)
			}
		})
	}
}

func TestLoggerLogAttrsBelowTheLevelWritesNothing(t *testing.T) {
	var nilCtx context.Context
	var buf bytes.Buffer
	l, err := New(Options{Writer: &buf, Level: slog.LevelWarn})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	l.LogAttrs(nilCtx, slog.LevelInfo, "quiet", slog.String("k", "v"))
	l.LogAttrs(nilCtx, slog.LevelWarn, "loud", slog.String("k", "v"))
	out := buf.String()
	if strings.Contains(out, "quiet") || !strings.Contains(out, "loud") {
		t.Errorf("output %q, want the warn record only", out)
	}
}

func TestNewWritesToStderrWithNoWriter(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	prev := os.Stderr
	os.Stderr = f
	t.Cleanup(func() { os.Stderr = prev })

	l, err := New(Options{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	l.InfoContext(t.Context(), "to stderr")
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(got, []byte("to stderr")) {
		t.Errorf("stderr holds %q, want the record", got)
	}
}

func TestEmptyDerivationsReturnTheHandler(t *testing.T) {
	r := newRedactor(redaction.NewRedaction())
	f := newFanout(slog.DiscardHandler, &downstreams{})
	for name, h := range map[string]slog.Handler{
		"fanout":    f,
		"following": newFollowingHandler(f, r),
	} {
		if got := h.WithAttrs(nil); got != h {
			t.Errorf("%s: WithAttrs(nil) returned a new handler", name)
		}
		if got := h.WithGroup(""); got != h {
			t.Errorf("%s: WithGroup(\"\") returned a new handler", name)
		}
	}
}

func TestHandlerPassesAttributesOfOtherKindsAsTheyAre(t *testing.T) {
	var got []slog.Attr
	l := Wrap(slog.DiscardHandler, HandlerOptions{
		Redaction:  redaction.NewRedaction().Payment(),
		Downstream: []slog.Handler{captureHandler{&got}},
	})
	l.InfoContext(t.Context(), "m", "ok", true, "d", slog.DurationValue(3))
	want := []slog.Attr{slog.Bool("ok", true), slog.Duration("d", 3)}
	if !slices.EqualFunc(got, want, slog.Attr.Equal) {
		t.Errorf("attributes %v, want %v", got, want)
	}
}

func TestHandlerJSONRedactsAByteArrayWrittenAsNumbers(t *testing.T) {
	secret := [10]byte([]byte("Bearer tok"))
	out, rec := logJSON(t, redaction.NewRedaction().HTTP(), func(l *slog.Logger) { l.Info("m", "v", secret) })
	if got, want := rec["v"], "Bearer [REDACTED:credential]"; got != want {
		t.Errorf("v = %v, want %v; output %s", got, want, out)
	}
}
