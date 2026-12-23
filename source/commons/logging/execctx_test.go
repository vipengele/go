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
	"go.vipengele.org/commons/redaction"
)

// nodeContext returns a context holding a child node under a parent node, with the property "tenant"
// set on the parent and "Authorization" on the child, and the IDs of the parent and the child.
func nodeContext(t *testing.T) (ctx context.Context, parentID, childID string) {
	t.Helper()
	parent, endParent := execctx.Child(t.Context())
	t.Cleanup(endParent)
	execctx.NewKey[string]("tenant").Set(parent, "acme")
	child, endChild := execctx.Child(parent)
	t.Cleanup(endChild)
	execctx.NewKey[string]("Authorization").Set(child, "Bearer abc123")
	return child, execctx.ID(parent), execctx.ID(child)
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
	ctx, parentID, childID := nodeContext(t)
	var out bytes.Buffer
	down := logtest.New()
	l := newLogger(t, logging.Options{
		Format: logging.FormatJSON, Writer: &out, Downstream: []slog.Handler{down},
		Redaction: redaction.NewRedaction().HTTP(),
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
		"execution_context.chain": parentID + "," + childID,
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
	l := logging.Wrap(rec, logging.HandlerOptions{Redaction: redaction.NewRedaction().HTTP()})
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
	l := logging.Wrap(rec, logging.HandlerOptions{Redaction: redaction.NewRedaction().HTTP()})
	slog.New(l.Handler()).InfoContext(ctx, "m")
	got := rec.Records()[0].Attrs
	if got["execution_context.id"] != childID || got["Authorization"] != "[REDACTED:credential]" {
		t.Errorf("attributes = %v", got)
	}
}

// assertEnrichedOnce fails unless out holds one JSON record carrying one execution_context key, one
// copy of each property, and no raw value of the Authorization property.
func assertEnrichedOnce(t *testing.T, out *bytes.Buffer) {
	t.Helper()
	s := out.String()
	for _, key := range []string{`"execution_context"`, `"tenant"`, `"Authorization"`} {
		if n := strings.Count(s, key); n != 1 {
			t.Errorf("record carries %s %d times, want 1:\n%s", key, n, s)
		}
	}
	if strings.Contains(s, "abc123") {
		t.Errorf("record holds the raw Authorization property:\n%s", s)
	}
	jsonLine(t, out)
}

func TestNestedLoggerAsDownstreamCarriesTheExecutionContextOnceUnderOuterKeyRules(t *testing.T) {
	redactions := map[string]struct {
		rule   redaction.Redaction
		marker string
	}{
		"id":                {redaction.NewRedaction().HTTP().Keys("id"), "[REDACTED]"},
		"execution_context": {redaction.NewRedaction().HTTP().Keys("execution_context"), "[REDACTED]"},
	}
	attach := map[string]func(inner *logging.Logger, r redaction.Redaction) *logging.Logger{
		"Options.Downstream": func(inner *logging.Logger, r redaction.Redaction) *logging.Logger {
			return logging.Wrap(slog.DiscardHandler, logging.HandlerOptions{Redaction: r, Downstream: []slog.Handler{inner.Handler()}})
		},
		"AddDownstream": func(inner *logging.Logger, r redaction.Redaction) *logging.Logger {
			outer := logging.Wrap(slog.DiscardHandler, logging.HandlerOptions{Redaction: r})
			outer.AddDownstream(inner.Handler())
			return outer
		},
		"Wrap": func(inner *logging.Logger, r redaction.Redaction) *logging.Logger {
			return logging.Wrap(inner.Handler(), logging.HandlerOptions{Redaction: r})
		},
	}
	for rname, red := range redactions {
		for aname, a := range attach {
			t.Run(rname+"/"+aname, func(t *testing.T) {
				ctx, _, _ := nodeContext(t)
				var out bytes.Buffer
				inner := newLogger(t, logging.Options{Format: logging.FormatJSON, Writer: &out})
				a(inner, red.rule).InfoContext(ctx, "m")
				assertEnrichedOnce(t, &out)
				got := jsonLine(t, &out)["execution_context"]
				if rname == "id" {
					group, _ := got.(map[string]any)
					got = group["id"]
				}
				if got != red.marker {
					t.Errorf("execution_context under the outer %s rule = %#v, want %q", rname, got, red.marker)
				}
			})
		}
	}
}

func TestDefaultOverALoggerDefaultCarriesTheExecutionContextOnce(t *testing.T) {
	cases := map[string]func(*logging.Logger) *logging.Logger{
		"Default":        func(l *logging.Logger) *logging.Logger { return l },
		"Default().With": func(l *logging.Logger) *logging.Logger { return l.With("a", 1) },
	}
	for name, derive := range cases {
		t.Run(name, func(t *testing.T) {
			restoreDefault(t)
			ctx, _, childID := nodeContext(t)
			var out bytes.Buffer
			installed := newLogger(t, logging.Options{Format: logging.FormatJSON, Writer: &out, Redaction: redaction.NewRedaction().HTTP()})
			slog.SetDefault(slog.New(installed.Handler()))

			derive(logging.Default()).InfoContext(ctx, "m", "list", []string{"x", "y"})
			assertEnrichedOnce(t, &out)
			line := jsonLine(t, &out)
			group, _ := line["execution_context"].(map[string]any)
			if group["id"] != childID || line["Authorization"] != "[REDACTED:credential]" {
				t.Errorf("written record = %v", line)
			}
			if list, ok := line["list"].([]any); !ok || len(list) != 2 {
				t.Errorf("list = %#v, want a JSON array", line["list"])
			}
		})
	}
}

func TestDefaultOverALoggerDefaultCarriesTheExecutionContextOnceInsideItsGroup(t *testing.T) {
	restoreDefault(t)
	ctx, _, childID := nodeContext(t)
	var out bytes.Buffer
	installed := newLogger(t, logging.Options{Format: logging.FormatJSON, Writer: &out, Redaction: redaction.NewRedaction().HTTP()})
	slog.SetDefault(slog.New(installed.Handler()))

	logging.Default().With("a", 1).WithGroup("g").InfoContext(ctx, "m")
	assertEnrichedOnce(t, &out)
	line := jsonLine(t, &out)
	g, _ := line["g"].(map[string]any)
	group, _ := g["execution_context"].(map[string]any)
	if group["id"] != childID || g["Authorization"] != "[REDACTED:credential]" || line["a"] != float64(1) {
		t.Errorf("written record = %v", line)
	}
}

// freshHandler writes a fresh record with the context of each record it handles through fresh.
type freshHandler struct{ fresh *logging.Logger }

func (h freshHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h freshHandler) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h freshHandler) WithGroup(string) slog.Handler            { return h }

func (h freshHandler) Handle(ctx context.Context, _ slog.Record) error {
	h.fresh.InfoContext(ctx, "fresh")
	return nil
}

func TestFreshRecordWrittenThroughANestedLoggerCarriesTheExecutionContext(t *testing.T) {
	ctx, _, childID := nodeContext(t)
	var out bytes.Buffer
	inner := newLogger(t, logging.Options{Format: logging.FormatJSON, Writer: &out, Redaction: redaction.NewRedaction().HTTP()})
	logging.Wrap(slog.DiscardHandler, logging.HandlerOptions{Downstream: []slog.Handler{freshHandler{fresh: inner}}}).InfoContext(ctx, "m")

	assertEnrichedOnce(t, &out)
	line := jsonLine(t, &out)
	group, _ := line["execution_context"].(map[string]any)
	if line["msg"] != "fresh" || group["id"] != childID || line["tenant"] != "acme" {
		t.Errorf("fresh record = %v, want the execution context of %s", line, childID)
	}
}

func TestCallerGroupKeyedExecutionContextHoldingTheCurrentIDIsWrittenBesideTheExecutionContext(t *testing.T) {
	ctx, parentID, childID := nodeContext(t)
	var out bytes.Buffer
	l := newLogger(t, logging.Options{Format: logging.FormatJSON, Writer: &out})
	l.LogAttrs(ctx, slog.LevelInfo, "m", slog.Group("execution_context", slog.String("id", childID)))

	if n := topLevelKeyCount(t, out.Bytes(), "execution_context"); n != 2 {
		t.Errorf("record carries %d execution_context keys, want 2:\n%s", n, out.String())
	}
	line := jsonLine(t, &out)
	group, _ := line["execution_context"].(map[string]any)
	if group["chain"] != parentID+","+childID || line["tenant"] != "acme" {
		t.Errorf("record = %v, want the execution context of %s last", line, childID)
	}
}

func TestCallerAttributeKeyedExecutionContextIsRedactedByItsOwnKey(t *testing.T) {
	ctx, _, _ := nodeContext(t)
	var out bytes.Buffer
	l := newLogger(t, logging.Options{
		Format:    logging.FormatJSON,
		Writer:    &out,
		Redaction: redaction.NewRedaction().Keys("execution_context"),
	})
	l.LogAttrs(ctx, slog.LevelInfo, "m", slog.String("execution_context", "forged-secret"))

	if s := out.String(); strings.Contains(s, "forged-secret") || strings.Contains(s, "execution_context_caller") {
		t.Errorf("record = %s, want the forged value redacted and no renamed key", s)
	}
}

// topLevelKeyCount returns how many times key occurs among the top-level keys of the JSON object
// data holds, counting duplicates a map would merge.
func topLevelKeyCount(t *testing.T, data []byte, key string) int {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(data))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		t.Fatalf("output is not a JSON object: %v\n%s", err, data)
	}
	n := 0
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			t.Fatalf("decoding key: %v\n%s", err, data)
		}
		if tok == key {
			n++
		}
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			t.Fatalf("decoding value: %v\n%s", err, data)
		}
	}
	return n
}
