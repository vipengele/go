package logging_test

import (
	"bytes"
	"context"
	"log/slog"
	"testing"
	"time"

	"go.vipengele.org/commons/execctx"
	"go.vipengele.org/commons/logging"
	"go.vipengele.org/commons/logging/logtest"
	"go.vipengele.org/commons/redaction"
	"go.vipengele.org/commons/securityctx"
)

// securityContext returns a context holding an execution context and, beneath it, a security
// context running as the user "alice", and the security context.
func securityContext(t *testing.T) (context.Context, securityctx.SecurityContext) {
	t.Helper()
	ctx, end := execctx.Isolated(t.Context())
	t.Cleanup(end)
	ctx, err := securityctx.Establish(ctx, securityctx.User("alice"))
	if err != nil {
		t.Fatalf("Establish: %v", err)
	}
	s, _ := securityctx.From(ctx)
	return ctx, s
}

// securityOnly is a context that holds the security context of its parent and no other value, so
// it holds no execution context node.
type securityOnly struct{ context.Context }

func (c securityOnly) Value(key any) any {
	if v, ok := c.Context.Value(key).(securityctx.SecurityContext); ok {
		return v
	}
	return nil
}

// securityGroup returns the security_context group of the one JSON record in out, failing unless
// the record carries it once.
func securityGroup(t *testing.T, out *bytes.Buffer) map[string]any {
	t.Helper()
	if n := topLevelKeyCount(t, out.Bytes(), "security_context"); n != 1 {
		t.Fatalf("record carries %d security_context keys, want 1:\n%s", n, out.String())
	}
	group, ok := jsonLine(t, out)["security_context"].(map[string]any)
	if !ok {
		t.Fatalf("security_context is not a group:\n%s", out.String())
	}
	return group
}

func TestRecordCarriesTheSecurityContextIdentityOnly(t *testing.T) {
	ctx, s := securityContext(t)
	var out bytes.Buffer
	newLogger(t, logging.Options{Format: logging.FormatJSON, Writer: &out}).InfoContext(ctx, "m")

	got := securityGroup(t, &out)
	want := map[string]any{"id": s.ID(), "principal_kind": "user", "principal_id": "alice"}
	if len(got) != len(want) {
		t.Errorf("security_context = %v, want only %v", got, want)
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("security_context.%s = %#v, want %#v", k, got[k], w)
		}
	}
}

func TestSecurityContextIsRedactedByTheLoggersRules(t *testing.T) {
	ctx, _ := securityContext(t)
	var out bytes.Buffer
	l := newLogger(t, logging.Options{
		Format: logging.FormatJSON, Writer: &out, Redaction: redaction.NewRedaction().Keys("principal_id"),
	})
	l.InfoContext(ctx, "m")

	if got := securityGroup(t, &out)["principal_id"]; got != "[REDACTED]" {
		t.Errorf("security_context.principal_id = %#v, want [REDACTED]", got)
	}
}

func TestContextWithoutSecurityContextCarriesNoGroup(t *testing.T) {
	ctx, end := execctx.Isolated(t.Context())
	t.Cleanup(end)
	var out bytes.Buffer
	newLogger(t, logging.Options{Format: logging.FormatJSON, Writer: &out}).InfoContext(ctx, "m")

	if n := topLevelKeyCount(t, out.Bytes(), "security_context"); n != 0 {
		t.Errorf("record carries %d security_context keys, want 0:\n%s", n, out.String())
	}
}

func TestSecurityContextWithoutExecutionContextNodeIsWritten(t *testing.T) {
	parent, s := securityContext(t)
	ctx := securityOnly{parent}
	if execctx.ID(ctx) != "" {
		t.Fatalf("context holds execution context %q, want none", execctx.ID(ctx))
	}
	var out bytes.Buffer
	newLogger(t, logging.Options{Format: logging.FormatJSON, Writer: &out}).InfoContext(ctx, "m")

	if got := securityGroup(t, &out)["id"]; got != s.ID() {
		t.Errorf("security_context.id = %#v, want %q", got, s.ID())
	}
	if n := topLevelKeyCount(t, out.Bytes(), "execution_context"); n != 0 {
		t.Errorf("record carries %d execution_context keys, want 0:\n%s", n, out.String())
	}
}

func TestLoggerWrappedTwiceCarriesTheSecurityContextOnceUnderOuterRules(t *testing.T) {
	ctx, _ := securityContext(t)
	var out bytes.Buffer
	inner := newLogger(t, logging.Options{Format: logging.FormatJSON, Writer: &out})
	outer := logging.Wrap(inner.Handler(), logging.HandlerOptions{Redaction: redaction.NewRedaction().Keys("principal_id")})
	outer.InfoContext(ctx, "m")

	if got := securityGroup(t, &out)["principal_id"]; got != "[REDACTED]" {
		t.Errorf("security_context.principal_id = %#v, want [REDACTED] by the outer rule", got)
	}
}

func TestSecurityContextGroupIsTheNameExecctxRefuses(t *testing.T) {
	const name = "security_context"
	func() {
		defer func() {
			if recover() == nil {
				t.Errorf("execctx.NewKey(%q) did not panic", name)
			}
		}()
		execctx.NewKey[string](name)
	}()

	ctx, _ := securityContext(t)
	attrs := securityctx.Attrs(ctx)
	if len(attrs) != 1 || attrs[0].Key != name || attrs[0].Value.Kind() != slog.KindGroup {
		t.Errorf("securityctx.Attrs = %v, want one group %q", attrs, name)
	}
}

func TestRecordHandedANilContextIsWrittenOnceWithoutEitherContext(t *testing.T) {
	rec := logtest.New()
	h := logging.Wrap(rec, logging.HandlerOptions{}).Handler()
	r := slog.NewRecord(time.Time{}, slog.LevelInfo, "m", 0)
	r.AddAttrs(slog.String("k", "v"))
	if err := h.Handle(nil, r); err != nil { //nolint:staticcheck // a nil context is the case under test
		t.Fatalf("Handle: %v", err)
	}
	rec.RequireRecord(t, slog.LevelInfo, "m", map[string]any{"k": "v"})
	if n := len(rec.Records()); n != 1 {
		t.Errorf("records = %d, want 1", n)
	}
	if got := rec.Records()[0].Attrs; len(got) != 1 {
		t.Errorf("attributes = %v, want k alone", got)
	}
}
