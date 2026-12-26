package ai

import "testing"

type wrappedContent struct{ Content }

func TestIsCacheable(t *testing.T) {
	tests := []struct {
		c    Content
		want bool
	}{
		{Text{Cache: true}, true},
		{Text{}, false},
		{ToolUse{Cache: true}, true},
		{ToolUse{}, false},
		{ToolResult{Cache: true}, true},
		{ToolResult{}, false},
		{Image{Cache: true}, true},
		{Image{}, false},
		{Reasoning{Text: "x", Opaque: []byte("y")}, false},
		{nil, false},
		{&Text{Cache: true}, false},
		{(*Text)(nil), false},
		{(*ToolUse)(nil), false},
		{(*ToolResult)(nil), false},
		{(*Image)(nil), false},
		{(*Reasoning)(nil), false},
		{wrappedContent{}, false},
	}
	for _, tc := range tests {
		if got := IsCacheable(tc.c); got != tc.want {
			t.Errorf("IsCacheable(%#v) = %v, want %v", tc.c, got, tc.want)
		}
	}
}
