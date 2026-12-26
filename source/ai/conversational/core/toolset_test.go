package conversational

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"go.vipengele.org/ai/core"
)

// newToolSet returns the specs as a set in the order given, unchecked, with no handlers.
func newToolSet(specs ...ToolSpec) ToolSet {
	tools := make([]Tool, len(specs))
	for i, s := range specs {
		tools[i] = Tool{spec: s}
	}
	return ToolSet{tools: tools}
}

type empty struct{}

func noop(context.Context, empty) (Result, error) { return Result{}, nil }

func mustTool(t *testing.T, name string) Tool {
	t.Helper()
	tool, err := NewTool(name, "", noop)
	if err != nil {
		t.Fatal(err)
	}
	return tool
}

func names(s ToolSet) string {
	var n []string
	for _, spec := range s.Specs() {
		n = append(n, spec.Name)
	}
	return strings.Join(n, ",")
}

func TestToolSet(t *testing.T) {
	if n := len((ToolSet{}).Specs()); n != 0 {
		t.Fatalf("zero ToolSet has %d specs", n)
	}
	s := newToolSet(ToolSpec{Name: "a", schema: json.RawMessage(`{}`)}, ToolSpec{Name: "b"})
	got := s.Specs()
	if len(got) != 2 || got[0].Name != "a" || got[1].Name != "b" || string(got[0].Schema()) != `{}` {
		t.Fatalf("Specs() = %+v", got)
	}
}

func TestToolSetLookup(t *testing.T) {
	s, err := NewToolSet(mustTool(t, "a"), mustTool(t, "b"), mustTool(t, "c").Uncached())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a", "b", "c"} {
		if got, ok := s.lookup(name); !ok || got.spec.Name != name {
			t.Fatalf("lookup(%q) = %q, %v", name, got.spec.Name, ok)
		}
	}
	if _, ok := s.lookup("d"); ok {
		t.Fatal("lookup of an unknown name found a tool")
	}
	if _, ok := (ToolSet{}).lookup("a"); ok {
		t.Fatal("the zero set found a tool")
	}
}

func TestNewToolSetPartition(t *testing.T) {
	s, err := NewToolSet(
		mustTool(t, "u1").Uncached(), mustTool(t, "c1"), mustTool(t, "u2").Uncached(), mustTool(t, "c2"),
	)
	if err != nil {
		t.Fatal(err)
	}
	if got := names(s); got != "c1,c2,u1,u2" {
		t.Fatalf("order = %s, want c1,c2,u1,u2", got)
	}
	if err := (Request{Tools: s, Messages: []ai.Message{{Role: ai.RoleUser}}}).Validate(); err != nil {
		t.Fatalf("Validate() = %v", err)
	}
}

func TestNewToolSetRejects(t *testing.T) {
	if _, err := NewToolSet(mustTool(t, "a"), mustTool(t, "b"), mustTool(t, "a").Uncached()); err == nil ||
		!strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("duplicate names: err = %v", err)
	}
	if _, err := NewToolSet(Tool{}); err == nil {
		t.Fatal("zero Tool accepted")
	}
	if s, err := NewToolSet(); err != nil || len(s.Specs()) != 0 {
		t.Fatalf("NewToolSet() = %v, %v", s, err)
	}
}
