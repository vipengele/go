package anthropic

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"go.vipengele.org/ai/conversational/core"
)

// breakpointPaths lists the location of every cache_control in the serialized body, as "tools.1",
// "system.0" or "messages.2.content.1", and fails when one sits anywhere else or carries a TTL other than
// ttl.
func breakpointPaths(t *testing.T, doc map[string]any, ttl string) []string {
	t.Helper()
	var found []string
	check := func(where string, block any) {
		m, ok := block.(map[string]any)
		if !ok {
			t.Fatalf("%s: not an object", where)
		}
		cc, ok := m["cache_control"]
		if !ok {
			return
		}
		want := map[string]any{"type": "ephemeral", "ttl": ttl}
		if !reflect.DeepEqual(cc, want) {
			t.Errorf("%s: cache_control = %v, want %v", where, cc, want)
		}
		if m["type"] == "thinking" || m["type"] == "redacted_thinking" {
			t.Errorf("%s: a thinking block carries a breakpoint", where)
		}
		found = append(found, where)
	}
	for _, key := range []string{"tools", "system"} {
		list, _ := doc[key].([]any)
		for i, b := range list {
			check(fmt.Sprintf("%s.%d", key, i), b)
		}
	}
	msgs, _ := doc["messages"].([]any)
	for i, m := range msgs {
		content, _ := m.(map[string]any)["content"].([]any)
		for j, b := range content {
			check(fmt.Sprintf("messages.%d.content.%d", i, j), b)
			nested, _ := b.(map[string]any)["content"].([]any)
			for k, n := range nested {
				check(fmt.Sprintf("messages.%d.content.%d.content.%d", i, j, k), n)
			}
		}
	}
	if _, ok := doc["cache_control"]; ok {
		t.Error("the request carries a top-level cache_control")
	}
	return found
}

// cachedConversation is a request whose tools and system prompt are wholly cacheable and whose messages
// lead with cacheable content and end with uncached content. The last cacheable content is followed by a
// reasoning block.
func cachedConversation(t *testing.T) conversational.Request {
	t.Helper()
	return conversational.Request{
		Tools: toolSet(t, newTool(t, "first"), newTool(t, "second")),
		System: conversational.Prompt{
			{Text: "stable 1", Cache: true}, {Text: "stable 2", Cache: true},
		},
		Messages: []conversational.Message{
			{Role: conversational.RoleUser, Content: []conversational.Content{conversational.Text{Text: "q1", Cache: true}}},
			{Role: conversational.RoleAssistant, Content: []conversational.Content{
				conversational.Text{Text: "a1", Cache: true},
				conversational.ToolUse{ID: "u", Name: "first", Input: json.RawMessage(`{}`), Cache: true},
			}},
			{Role: conversational.RoleUser, Content: []conversational.Content{
				conversational.ToolResult{ToolUseID: "u", Content: []conversational.Content{conversational.Text{Text: "r"}}, Cache: true},
			}},
			{Role: conversational.RoleAssistant, Content: []conversational.Content{
				conversational.Reasoning{Text: "hmm", Opaque: []byte("sig")},
				conversational.Text{Text: "a2"},
			}},
			userText("q2"),
		},
	}
}

func TestBreakpointsOnTheLastCacheableOfEachPrefix(t *testing.T) {
	req := cachedConversation(t)
	if err := req.Validate(); err != nil {
		t.Fatal(err)
	}
	doc := decoded(t, testSettings(), req)
	got := breakpointPaths(t, doc, "5m")
	want := []string{"tools.1", "system.1", "messages.2.content.0"}
	if !slices.Equal(got, want) {
		t.Errorf("breakpoints = %v, want %v", got, want)
	}
}

func TestUncachedToolFollowsCachedOnes(t *testing.T) {
	req := cachedConversation(t)
	req.Tools = toolSet(t, newTool(t, "late").Uncached(), newTool(t, "first"), newTool(t, "second"))
	doc := decoded(t, testSettings(), req)
	var names []string
	for _, tool := range doc["tools"].([]any) {
		names = append(names, tool.(map[string]any)["name"].(string))
	}
	if want := []string{"first", "second", "late"}; !slices.Equal(names, want) {
		t.Errorf("tools = %v, want %v", names, want)
	}
	if _, ok := path(t, doc, "tools", 2).(map[string]any)["cache_control"]; ok {
		t.Error("the uncached tool carries a breakpoint")
	}
}

func TestUncachedToolLeavesLaterPrefixesUncached(t *testing.T) {
	req := cachedConversation(t)
	req.Tools = toolSet(t, newTool(t, "first"), newTool(t, "late").Uncached())
	if err := req.Validate(); err != nil {
		t.Fatal(err)
	}
	got := breakpointPaths(t, decoded(t, testSettings(), req), "5m")
	if want := []string{"tools.0"}; !slices.Equal(got, want) {
		t.Errorf("breakpoints = %v, want %v", got, want)
	}
}

func TestUnmarkedSystemBlockLeavesMessagesUncached(t *testing.T) {
	req := cachedConversation(t)
	req.System = append(req.System, conversational.Text{Text: "today is Friday"})
	if err := req.Validate(); err != nil {
		t.Fatal(err)
	}
	got := breakpointPaths(t, decoded(t, testSettings(), req), "5m")
	if want := []string{"tools.1", "system.1"}; !slices.Equal(got, want) {
		t.Errorf("breakpoints = %v, want %v", got, want)
	}
}

func TestBlankUnmarkedSystemBlockKeepsMessageBreakpoint(t *testing.T) {
	req := cachedConversation(t)
	req.System = append(req.System, conversational.Text{Text: " \n"})
	if err := req.Validate(); err != nil {
		t.Fatal(err)
	}
	got := breakpointPaths(t, decoded(t, testSettings(), req), "5m")
	if want := []string{"tools.1", "system.1", "messages.2.content.0"}; !slices.Equal(got, want) {
		t.Errorf("breakpoints = %v, want %v", got, want)
	}
}

func TestBreakpointTTL(t *testing.T) {
	for _, tt := range []struct {
		name string
		ttl  string
		s    func(*settings)
	}{
		{"default", "5m", func(*settings) {}},
		{"1h", "1h", func(s *settings) { s.cacheTTL = cacheTTL1h }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := testSettings()
			tt.s(&s)
			if got := breakpointPaths(t, decoded(t, s, cachedConversation(t)), tt.ttl); len(got) != 3 {
				t.Errorf("breakpoints = %v, want 3", got)
			}
		})
	}
}

func TestNoBreakpointOnReasoning(t *testing.T) {
	req := conversational.Request{Messages: []conversational.Message{
		{Role: conversational.RoleUser, Content: []conversational.Content{conversational.Text{Text: "q", Cache: true}}},
		{Role: conversational.RoleAssistant, Content: []conversational.Content{
			conversational.Reasoning{Text: "r1", Opaque: []byte("s1")},
			conversational.Text{Text: "a", Cache: true},
			conversational.Reasoning{Text: "r2", Opaque: []byte("s2")},
		}},
		{Role: conversational.RoleAssistant, Content: []conversational.Content{
			conversational.Reasoning{Text: "r3", Opaque: []byte("s3")},
		}},
	}}
	got := breakpointPaths(t, decoded(t, testSettings(), req), "5m")
	if want := []string{"messages.1.content.1"}; !slices.Equal(got, want) {
		t.Errorf("breakpoints = %v, want %v", got, want)
	}
}

func TestNoBreakpointWithoutCacheableItems(t *testing.T) {
	req := conversational.Request{
		Tools:    toolSet(t, newTool(t, "a").Uncached()),
		System:   conversational.Prompt{{Text: "s"}},
		Messages: []conversational.Message{userText("q")},
	}
	if got := breakpointPaths(t, decoded(t, testSettings(), req), "5m"); len(got) != 0 {
		t.Errorf("breakpoints = %v, want none", got)
	}
}

func TestAtMostThreeBreakpoints(t *testing.T) {
	var tools []conversational.Tool
	var system conversational.Prompt
	var content []conversational.Content
	for i := range 6 {
		tools = append(tools, newTool(t, fmt.Sprintf("t%d", i)))
		system = append(system, conversational.Text{Text: fmt.Sprintf("s%d", i), Cache: true})
		content = append(content,
			conversational.Text{Text: fmt.Sprintf("c%d", i), Cache: true},
			conversational.Image{MediaType: "image/png", Data: []byte{byte(i)}, Cache: true})
	}
	req := conversational.Request{
		Tools:  toolSet(t, tools...),
		System: system,
		Messages: []conversational.Message{
			{Role: conversational.RoleUser, Content: content},
			{Role: conversational.RoleAssistant, Content: []conversational.Content{conversational.Text{Text: "a", Cache: true}}},
			{Role: conversational.RoleUser, Content: content},
		},
	}
	got := breakpointPaths(t, decoded(t, testSettings(), req), "5m")
	want := []string{"tools.5", "system.5", "messages.2.content.11"}
	if !slices.Equal(got, want) {
		t.Errorf("breakpoints = %v, want %v", got, want)
	}
}

func TestLastIndex(t *testing.T) {
	even := func(n int) bool { return n%2 == 0 }
	for _, tt := range []struct {
		in   []int
		want int
	}{
		{nil, -1},
		{[]int{1, 3}, -1},
		{[]int{2, 1, 4, 3}, 2},
		{[]int{1, 2}, 1},
	} {
		if got := lastIndex(tt.in, even); got != tt.want {
			t.Errorf("lastIndex(%v) = %d, want %d", tt.in, got, tt.want)
		}
	}
}

func TestBreakpointSkipsEmptyText(t *testing.T) {
	req := conversational.Request{
		System: conversational.Prompt{{Text: "stable", Cache: true}, {Text: "", Cache: true}, {Text: " \n", Cache: true}},
		Messages: []conversational.Message{
			{Role: conversational.RoleAssistant, Content: []conversational.Content{
				conversational.Text{Text: "kept", Cache: true},
				conversational.Text{Text: "", Cache: true},
				conversational.Text{Text: "\n\n", Cache: true},
			}},
		},
	}
	got := breakpointPaths(t, decoded(t, testSettings(), req), "5m")
	want := []string{"system.0", "messages.0.content.0"}
	if !slices.Equal(got, want) {
		t.Errorf("breakpoints = %v, want %v", got, want)
	}
}

func TestFullyMarkedRequestValidatesAndGetsEveryPrefixBreakpoint(t *testing.T) {
	req := conversational.Request{
		Tools: toolSet(t, newTool(t, "first"), newTool(t, "second")),
		System: conversational.Prompt{
			{Text: "stable 1", Cache: true}, {Text: "stable 2", Cache: true},
		},
		Messages: []conversational.Message{
			{Role: conversational.RoleUser, Content: []conversational.Content{
				conversational.Text{Text: "q1", Cache: true},
				conversational.Image{MediaType: "image/png", Data: []byte{1}, Cache: true},
			}},
			{Role: conversational.RoleAssistant, Content: []conversational.Content{
				conversational.Reasoning{Text: "hmm", Opaque: []byte("sig")},
				conversational.Text{Text: "a1", Cache: true},
				conversational.ToolUse{ID: "u", Name: "first", Input: json.RawMessage(`{}`), Cache: true},
			}},
			{Role: conversational.RoleUser, Content: []conversational.Content{
				conversational.ToolResult{ToolUseID: "u", Content: []conversational.Content{conversational.Text{Text: "r"}}, Cache: true},
				conversational.Text{Text: "q2", Cache: true},
			}},
		},
	}
	if err := req.Validate(); err != nil {
		t.Fatal(err)
	}
	got := breakpointPaths(t, decoded(t, testSettings(), req), "5m")
	want := []string{"tools.1", "system.1", "messages.2.content.1"}
	if !slices.Equal(got, want) {
		t.Errorf("breakpoints = %v, want %v", got, want)
	}
}
