package logging_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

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

// sameIdentityHandler forwards each record to nested, then writes there a distinct record with the
// same context, the zero time, the record's level and PC 0.
type sameIdentityHandler struct{ nested slog.Handler }

func (h sameIdentityHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h sameIdentityHandler) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h sameIdentityHandler) WithGroup(string) slog.Handler            { return h }

func (h sameIdentityHandler) Handle(ctx context.Context, rec slog.Record) error {
	if err := h.nested.Handle(ctx, rec); err != nil {
		return err
	}
	return h.nested.Handle(ctx, slog.NewRecord(time.Time{}, rec.Level, "second", 0))
}

func TestDistinctRecordsSharingTimeLevelAndPCEachCarryTheExecutionContextOnce(t *testing.T) {
	ctx, _, childID := nodeContext(t)
	var out bytes.Buffer
	nested := newLogger(t, logging.Options{Format: logging.FormatJSON, Writer: &out})
	outer := logging.Wrap(slog.DiscardHandler, logging.HandlerOptions{
		Downstream: []slog.Handler{sameIdentityHandler{nested: nested.Handler()}},
	})
	if err := outer.Handler().Handle(ctx, slog.NewRecord(time.Time{}, slog.LevelInfo, "first", 0)); err != nil {
		t.Fatal(err)
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("written %d records, want 2:\n%s", len(lines), out.String())
	}
	for _, l := range lines {
		if n := strings.Count(l, `"execution_context"`); n != 1 {
			t.Errorf("record carries the execution context %d times, want 1:\n%s", n, l)
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(l), &rec); err != nil {
			t.Fatalf("record is not JSON: %v\n%s", err, l)
		}
		group, _ := rec["execution_context"].(map[string]any)
		if group["id"] != childID {
			t.Errorf("record = %v, want the execution context of %s", rec, childID)
		}
	}
}

// adapterHandler forwards each record to next with its time truncated to the hour and its level
// raised to warn.
type adapterHandler struct{ next slog.Handler }

func (h adapterHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h adapterHandler) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h adapterHandler) WithGroup(string) slog.Handler            { return h }

func (h adapterHandler) Handle(ctx context.Context, rec slog.Record) error {
	rec = rec.Clone()
	rec.Time = rec.Time.Truncate(time.Hour)
	rec.Level = slog.LevelWarn
	return h.next.Handle(ctx, rec)
}

func TestRecordAnAdapterChangesBeforeANestedLoggerCarriesTheExecutionContextOnce(t *testing.T) {
	ctx, _, _ := nodeContext(t)
	var out bytes.Buffer
	nested := newLogger(t, logging.Options{Format: logging.FormatJSON, Writer: &out})
	logging.Wrap(slog.DiscardHandler, logging.HandlerOptions{
		Downstream: []slog.Handler{adapterHandler{next: nested.Handler()}},
	}).InfoContext(ctx, "m")
	if n := strings.Count(out.String(), `"execution_context"`); n != 1 {
		t.Errorf("record carries the execution context %d times, want 1:\n%s", n, out.String())
	}
}

// captureHandler keeps each record it handles as it arrives.
type captureHandler struct{ records *[]slog.Record }

func (h captureHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h captureHandler) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h captureHandler) WithGroup(string) slog.Handler            { return h }

func (h captureHandler) Handle(_ context.Context, rec slog.Record) error {
	*h.records = append(*h.records, rec.Clone())
	return nil
}

func TestCallerAttributeKeyedExecutionContextCannotSuppressTheExecutionContext(t *testing.T) {
	cases := []struct {
		name   string
		log    func(l *logging.Logger, ctx context.Context)
		caller slog.Value
	}{
		{
			name: "group",
			log: func(l *logging.Logger, ctx context.Context) {
				l.InfoContext(ctx, "m", slog.Group("execution_context", slog.String("id", "forged")))
			},
			caller: slog.GroupValue(slog.String("id", "forged")),
		},
		{
			name: "string",
			log: func(l *logging.Logger, ctx context.Context) {
				l.LogAttrs(ctx, slog.LevelInfo, "m", slog.String("execution_context", "forged"))
			},
			caller: slog.StringValue("forged"),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, rootID, childID := nodeContext(t)
			var records []slog.Record
			tc.log(logging.Wrap(captureHandler{records: &records}, logging.HandlerOptions{}), ctx)
			if len(records) != 1 {
				t.Fatalf("records = %d, want 1", len(records))
			}

			var callerKept, real bool
			var tenant any
			records[0].Attrs(func(a slog.Attr) bool {
				switch a.Key {
				case "execution_context":
					v := a.Value.Resolve()
					if v.Equal(tc.caller) {
						callerKept = true
						return true
					}
					members := map[string]string{}
					for _, m := range v.Group() {
						members[m.Key] = m.Value.String()
					}
					real = members["id"] == childID && members["chain"] == rootID+","+childID
				case "tenant":
					tenant = a.Value.Any()
				}
				return true
			})
			if !callerKept || !real || tenant != "acme" {
				t.Errorf("caller attribute kept = %v, execution context of %s = %v, tenant = %#v; record attributes: %v",
					callerKept, childID, real, tenant, attrList(records[0]))
			}
		})
	}
}

// attrList returns the top-level attributes of rec.
func attrList(rec slog.Record) []slog.Attr {
	var attrs []slog.Attr
	rec.Attrs(func(a slog.Attr) bool {
		attrs = append(attrs, a)
		return true
	})
	return attrs
}
