package execctx

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"reflect"
	"strings"
	"testing"
)

// groupOf returns the attributes of the execution_context group, the first of attrs.
func groupOf(t *testing.T, attrs []slog.Attr) map[string]string {
	t.Helper()
	if len(attrs) == 0 || attrs[0].Key != "execution_context" || attrs[0].Value.Kind() != slog.KindGroup {
		t.Fatalf("first attr = %v, want the execution_context group", attrs)
	}
	got := make(map[string]string)
	for _, a := range attrs[0].Value.Group() {
		got[a.Key] = a.Value.String()
	}
	return got
}

// props returns the attributes after the group as "name=value" strings, in order.
func props(attrs []slog.Attr) []string {
	var out []string
	for _, a := range attrs[1:] {
		out = append(out, a.Key+"="+a.Value.String())
	}
	return out
}

func TestAttrsWithoutNodeIsEmpty(t *testing.T) {
	t.Parallel()
	if got := Attrs(t.Context()); len(got) != 0 {
		t.Errorf("Attrs = %v, want empty", got)
	}
}

func TestAttrsGroupHoldsIDChainAndEntryPoint(t *testing.T) {
	t.Parallel()
	root, rootDone := Child(t.Context())
	defer rootDone()
	req, reqDone := ContinueFrom(root, "caller-1", "")
	defer reqDone()
	leaf, leafDone := Child(req)
	defer leafDone()

	g := groupOf(t, Attrs(leaf))
	if g["id"] != ID(leaf) {
		t.Errorf("id = %q, want %q", g["id"], ID(leaf))
	}
	want := strings.Join([]string{ID(root), "caller-1", ID(req), ID(leaf)}, ",")
	if g["chain"] != want {
		t.Errorf("chain = %q, want %q", g["chain"], want)
	}
	if g["entry_point"] != nodeFrom(leaf).entry.format() || g["entry_point"] == "" {
		t.Errorf("entry_point = %q, want %q", g["entry_point"], nodeFrom(leaf).entry.format())
	}
	if len(g) != 3 {
		t.Errorf("group = %v, want id, chain and entry_point only", g)
	}
}

func TestAttrsOmitsEmptyEntryPoint(t *testing.T) {
	t.Parallel()
	ctx, done := ContinueFrom(t.Context(), "caller-1", "")
	defer done()
	remote := with(t.Context(), nodeFrom(ctx).parent)

	g := groupOf(t, Attrs(remote))
	if _, ok := g["entry_point"]; ok {
		t.Errorf("group = %v, want no entry_point", g)
	}
	if g["id"] != "caller-1" || g["chain"] != "caller-1" {
		t.Errorf("group = %v, want id and chain caller-1", g)
	}
}

func TestAttrsFlattensPropertiesNearestWinsInStableOrder(t *testing.T) {
	t.Parallel()
	root, rootDone := Child(t.Context())
	defer rootDone()
	child, childDone := Child(root)
	defer childDone()

	NewKey[string]("zeta").Set(root, "root")
	NewKey[string]("tenant").Set(root, "root")
	NewKey[string]("tenant").Set(child, "child")
	NewKey[int]("alpha").Set(child, 1)
	NewKey[string]("alpha").Set(root, "a")

	want := []string{"alpha=1", "alpha=a", "tenant=child", "zeta=root"}
	for range 20 {
		if got := props(Attrs(child)); !reflect.DeepEqual(got, want) {
			t.Fatalf("properties = %v, want %v", got, want)
		}
	}
	if got, want := props(Attrs(root)), []string{"alpha=a", "tenant=root", "zeta=root"}; !reflect.DeepEqual(got, want) {
		t.Errorf("root properties = %v, want %v", got, want)
	}
}

func TestAttrsWritesCorrelationIDOutsideTheGroup(t *testing.T) {
	t.Parallel()
	ctx, done := ContinueFrom(t.Context(), "", "op1")
	defer done()
	NewKey[string]("alpha").Set(ctx, "a")

	attrs := Attrs(ctx)
	if got, want := props(attrs), []string{"correlation_id=op1", "alpha=a"}; !reflect.DeepEqual(got, want) {
		t.Errorf("attributes after the group = %v, want %v", got, want)
	}
	if g := groupOf(t, attrs); len(g) != 3 {
		t.Errorf("group = %v, want id, chain and entry_point only", g)
	}

	none, noneDone := Child(t.Context())
	defer noneDone()
	if got := props(Attrs(none)); len(got) != 0 {
		t.Errorf("attributes of a node with no Correlation ID = %v, want none", got)
	}
}

func TestAttrsThroughJSONHandler(t *testing.T) {
	t.Parallel()
	ctx, done := Child(t.Context())
	defer done()
	NewKey[string]("tenant").Set(ctx, "acme")
	NewKey[int]("attempt").Set(ctx, 3)

	var buf bytes.Buffer
	slog.New(slog.NewJSONHandler(&buf, nil)).LogAttrs(ctx, slog.LevelInfo, "msg", Attrs(ctx)...)

	var record struct {
		ExecutionContext struct {
			ID         string `json:"id"`
			Chain      string `json:"chain"`
			EntryPoint string `json:"entry_point"`
		} `json:"execution_context"`
		Tenant  string `json:"tenant"`
		Attempt int    `json:"attempt"`
	}
	if err := json.Unmarshal(buf.Bytes(), &record); err != nil {
		t.Fatalf("record %s: %v", buf.String(), err)
	}
	ec := record.ExecutionContext
	if ec.ID != ID(ctx) || ec.Chain != ID(ctx) || ec.EntryPoint == "" {
		t.Errorf("execution_context = %+v, want id and chain %s and an entry point", ec, ID(ctx))
	}
	if record.Tenant != "acme" || record.Attempt != 3 {
		t.Errorf("tenant, attempt = %q, %d, want acme, 3", record.Tenant, record.Attempt)
	}
}

func TestAttrsThroughTextHandler(t *testing.T) {
	t.Parallel()
	root, rootDone := Child(t.Context())
	defer rootDone()
	ctx, done := Child(root)
	defer done()

	var buf bytes.Buffer
	slog.New(slog.NewTextHandler(&buf, nil)).LogAttrs(ctx, slog.LevelInfo, "msg", Attrs(ctx)...)

	want := " execution_context.chain=" + ID(root) + "," + ID(ctx) + " "
	if !strings.Contains(buf.String(), want) {
		t.Errorf("record %q does not contain %q", buf.String(), want)
	}
}
