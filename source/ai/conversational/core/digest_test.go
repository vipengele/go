package conversational

import (
	"context"
	"regexp"
	"testing"

	"go.vipengele.org/ai/core"
)

type digestIn struct {
	Q string `json:"q"`
}

type digestOtherIn struct {
	N int `json:"n"`
}

func digestTool[In any](t *testing.T, name, desc string) Tool {
	t.Helper()
	tool, err := NewTool(name, desc, func(context.Context, In) (Result, error) { return Result{}, nil })
	if err != nil {
		t.Fatal(err)
	}
	return tool
}

func digestSet(t *testing.T, tools ...Tool) ToolSet {
	t.Helper()
	s, err := NewToolSet(tools...)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestPromptDigest(t *testing.T) {
	format := regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	base := PromptDigest(ai.Prompt{{Text: "be brief"}, {Text: "be kind"}})
	if !format.MatchString(base) {
		t.Fatalf("digest %q is not sha256:<64 hex>", base)
	}
	if got := PromptDigest(ai.Prompt{{Text: "be brief"}, {Text: "be kind"}}); got != base {
		t.Errorf("equal prompts digest differently: %q vs %q", got, base)
	}
	if got := PromptDigest(ai.Prompt{{Text: "be brief", Cache: true}, {Text: "be kind", Cache: true}}); got != base {
		t.Error("the Cache mark changes the digest")
	}
	if got := PromptDigest(ai.Prompt{{Text: "be brief"}, {Text: "be wise"}}); got == base {
		t.Error("a changed word keeps the digest")
	}
	split := map[string]ai.Prompt{
		"ab,c": {{Text: "ab"}, {Text: "c"}},
		"a,bc": {{Text: "a"}, {Text: "bc"}},
		"abc":  {{Text: "abc"}},
	}
	seen := map[string]string{}
	for name, p := range split {
		d := PromptDigest(p)
		if other, ok := seen[d]; ok {
			t.Errorf("%s and %s digest equally", name, other)
		}
		seen[d] = name
	}
}

func TestToolSetDigest(t *testing.T) {
	format := regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	base := ToolSetDigest(digestSet(t, digestTool[digestIn](t, "search", "finds things")))
	if !format.MatchString(base) {
		t.Fatalf("digest %q is not sha256:<64 hex>", base)
	}
	tests := []struct {
		name string
		set  ToolSet
		same bool
	}{
		{"equal", digestSet(t, digestTool[digestIn](t, "search", "finds things")), true},
		{"uncached mark", digestSet(t, digestTool[digestIn](t, "search", "finds things").Uncached()), true},
		{"name", digestSet(t, digestTool[digestIn](t, "lookup", "finds things")), false},
		{"description", digestSet(t, digestTool[digestIn](t, "search", "finds stuff")), false},
		{"schema", digestSet(t, digestTool[digestOtherIn](t, "search", "finds things")), false},
		{"empty", ToolSet{}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ToolSetDigest(tt.set) == base; got != tt.same {
				t.Errorf("digest equal to base = %v, want %v", got, tt.same)
			}
		})
	}
}
