package logging_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"go.vipengele.org/commons/execctx"
	"go.vipengele.org/commons/logging"
	"go.vipengele.org/commons/logging/logtest"
)

// nodeContext returns a context holding a child node under a root, with the property "tenant" set
// on the root and "Authorization" on the child, and the IDs of the root and the child.
func nodeContext(t *testing.T) (ctx context.Context, rootID, childID string) {
	t.Helper()
	root, endRoot := execctx.Isolated(t.Context())
	t.Cleanup(endRoot)
	execctx.NewKey[string]("tenant").Set(root, "acme")
	child, endChild := execctx.Entry(root)
	t.Cleanup(endChild)
	execctx.NewKey[string]("Authorization").Set(child, "Bearer abc123")
	return child, execctx.ID(root), execctx.ID(child)
}

// jsonLine decodes the one JSON record in out.
func jsonLine(t *testing.T, out *bytes.Buffer) map[string]any {
	t.Helper()
	var rec map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &rec); err != nil {
		t.Fatalf("output is not one JSON record: %v\n%s", err, out.String())
	}
	return rec
}

func TestRecordCarriesTheExecutionContextRedactedToWriterAndDownstream(t *testing.T) {
	ctx, rootID, childID := nodeContext(t)
	var out bytes.Buffer
	down := logtest.New()
	l := newLogger(t, logging.Options{
		Format: logging.FormatJSON, Writer: &out, Downstream: []slog.Handler{down},
		Redaction: logging.NewRedaction().HTTP(),
	})
	l.InfoContext(ctx, "m", "k", "v")

	r := down.Records()
	if len(r) != 1 {
		t.Fatalf("downstream records = %+v, want 1", r)
	}
	got := r[0].Attrs
	want := map[string]any{
		"k":                       "v",
		"execution_context.id":    childID,
		"execution_context.chain": rootID + "," + childID,
		"tenant":                  "acme",
		"Authorization":           "[REDACTED:credential]",
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("downstream %s = %#v, want %#v", k, got[k], w)
		}
	}
	if ep, _ := got["execution_context.entry_point"].(string); !strings.Contains(ep, "execctx_test.go") {
		t.Errorf("downstream entry_point = %#v, want the line that started the node", got["execution_context.entry_point"])
	}

	line := jsonLine(t, &out)
	group, _ := line["execution_context"].(map[string]any)
	if group["id"] != childID || line["tenant"] != "acme" || line["Authorization"] != "[REDACTED:credential]" {
		t.Errorf("written record = %v", line)
	}
	assertNoSecret(t, out.String())
}

func TestContextWithoutNodeAddsNothing(t *testing.T) {
	rec := logtest.New()
	logging.Wrap(rec, logging.HandlerOptions{}).InfoContext(t.Context(), "m", "k", "v")
	rec.RequireRecord(t, slog.LevelInfo, "m", map[string]any{"k": "v"})
	if got := rec.Records()[0].Attrs; len(got) != 1 {
		t.Errorf("attributes = %v, want k alone", got)
	}
}

func TestRecordUnderAGroupCarriesTheExecutionContextInsideIt(t *testing.T) {
	ctx, _, childID := nodeContext(t)
	rec := logtest.New()
	l := logging.Wrap(rec, logging.HandlerOptions{Redaction: logging.NewRedaction().HTTP()})
	l.With("a", 1).WithGroup("g").InfoContext(ctx, "m")
	got := rec.Records()[0].Attrs
	if got["g.execution_context.id"] != childID || got["g.tenant"] != "acme" ||
		got["g.Authorization"] != "[REDACTED:credential]" || got["a"] != int64(1) {
		t.Errorf("attributes = %v", got)
	}
	if _, ok := got["execution_context.id"]; ok {
		t.Errorf("attributes outside the group: %v", got)
	}
}

func TestSlogLoggerOverTheHandlerCarriesTheExecutionContext(t *testing.T) {
	ctx, _, childID := nodeContext(t)
	rec := logtest.New()
	l := logging.Wrap(rec, logging.HandlerOptions{Redaction: logging.NewRedaction().HTTP()})
	slog.New(l.Handler()).InfoContext(ctx, "m")
	got := rec.Records()[0].Attrs
	if got["execution_context.id"] != childID || got["Authorization"] != "[REDACTED:credential]" {
		t.Errorf("attributes = %v", got)
	}
}

func TestDefaultOverALoggerDefaultCarriesTheExecutionContextOnceInsideItsGroup(t *testing.T) {
	restoreDefault(t)
	ctx, _, childID := nodeContext(t)
	var out bytes.Buffer
	installed := newLogger(t, logging.Options{Format: logging.FormatJSON, Writer: &out, Redaction: logging.NewRedaction().HTTP()})
	slog.SetDefault(slog.New(installed.Handler()))

	logging.Default().With("a", 1).WithGroup("g").InfoContext(ctx, "m")
	if n := strings.Count(out.String(), `"execution_context"`); n != 1 {
		t.Fatalf("record carries the execution context %d times, want 1:\n%s", n, out.String())
	}
	line := jsonLine(t, &out)
	g, _ := line["g"].(map[string]any)
	group, _ := g["execution_context"].(map[string]any)
	if group["id"] != childID || g["Authorization"] != "[REDACTED:credential]" || line["a"] != float64(1) {
		t.Errorf("written record = %v", line)
	}
	assertNoSecret(t, out.String())
}

func TestLoggerHandedInAsDownstreamAddsTheExecutionContextOnce(t *testing.T) {
	ctx, _, _ := nodeContext(t)
	var out bytes.Buffer
	inner := newLogger(t, logging.Options{Format: logging.FormatJSON, Writer: &out})
	logging.Wrap(slog.DiscardHandler, logging.HandlerOptions{Downstream: []slog.Handler{inner.Handler()}}).InfoContext(ctx, "m")
	if n := strings.Count(out.String(), `"execution_context"`); n != 1 {
		t.Errorf("record carries the execution context %d times, want 1:\n%s", n, out.String())
	}
}

// relayHandler hands each record to forward, and writes a fresh record with the same context
// through fresh.
type relayHandler struct {
	forward slog.Handler
	fresh   *logging.Logger
}

func (h relayHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h relayHandler) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h relayHandler) WithGroup(string) slog.Handler            { return h }

func (h relayHandler) Handle(ctx context.Context, rec slog.Record) error {
	if err := h.forward.Handle(ctx, rec); err != nil {
		return err
	}
	h.fresh.InfoContext(ctx, "fresh")
	return nil
}

func TestFreshRecordADownstreamWritesWithTheContextCarriesTheExecutionContext(t *testing.T) {
	ctx, _, childID := nodeContext(t)
	var forwarded, fresh bytes.Buffer
	nested := newLogger(t, logging.Options{Format: logging.FormatJSON, Writer: &forwarded})
	other := newLogger(t, logging.Options{Format: logging.FormatJSON, Writer: &fresh})
	relay := relayHandler{forward: nested.Handler(), fresh: other}
	logging.Wrap(slog.DiscardHandler, logging.HandlerOptions{Downstream: []slog.Handler{relay}}).InfoContext(ctx, "m")

	if n := strings.Count(forwarded.String(), `"execution_context"`); n != 1 {
		t.Errorf("forwarded record carries the execution context %d times, want 1:\n%s", n, forwarded.String())
	}
	line := jsonLine(t, &fresh)
	group, _ := line["execution_context"].(map[string]any)
	if group["id"] != childID || line["tenant"] != "acme" {
		t.Errorf("fresh record = %v, want the execution context of %s", line, childID)
	}
}
