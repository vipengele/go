package conversational

import "testing"

func TestContentCacheMark(t *testing.T) {
	tests := []struct {
		c    Content
		want bool
	}{
		{Text{Cache: true}, true},
		{Text{}, false},
		{ToolUse{Cache: true}, true},
		{ToolResult{Cache: true}, true},
		{Image{Cache: true}, true},
		{Image{}, false},
		{Reasoning{Text: "x", Opaque: []byte("y")}, false},
	}
	for _, tc := range tests {
		if got := tc.c.cached(); got != tc.want {
			t.Errorf("%#v.cached() = %v, want %v", tc.c, got, tc.want)
		}
	}
}
