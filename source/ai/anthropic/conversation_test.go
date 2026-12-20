package anthropic

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"

	"go.vipengele.org/ai/conversational/core"
)

func weatherTools(t testing.TB) conversational.ToolSet {
	t.Helper()
	type lookup struct {
		City string `json:"city" description:"the city to look up"`
	}
	weather, err := conversational.NewTool("weather", "Reports the weather of a city.",
		func(_ context.Context, in lookup) (conversational.Result, error) {
			return conversational.Result{Content: []conversational.Content{
				conversational.Text{Text: "sunny in " + in.City},
			}}, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	tools, err := conversational.NewToolSet(weather)
	if err != nil {
		t.Fatal(err)
	}
	return tools
}

// markCached returns msgs with every block that has a mark marked cacheable, so the next request caches the
// conversation so far. Reasoning has no mark and stays as it is.
func markCached(msgs []conversational.Message) []conversational.Message {
	out := make([]conversational.Message, len(msgs))
	for i, m := range msgs {
		content := make([]conversational.Content, len(m.Content))
		for j, c := range m.Content {
			switch c := c.(type) {
			case conversational.Text:
				c.Cache = true
				content[j] = c
			case conversational.ToolUse:
				c.Cache = true
				content[j] = c
			case conversational.ToolResult:
				c.Cache = true
				content[j] = c
			default:
				content[j] = c
			}
		}
		out[i] = conversational.Message{Role: m.Role, Content: content}
	}
	return out
}

// breakpointBlocks lists the blocks of a request body that carry cache_control, as "system.0",
// "tools.0" or "messages.<i>.<j>".
func breakpointBlocks(t *testing.T, body []byte) []string {
	t.Helper()
	var doc struct {
		System   []map[string]any `json:"system"`
		Tools    []map[string]any `json:"tools"`
		Messages []struct {
			Content []map[string]any `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatal(err)
	}
	var out []string
	mark := func(name string, i int, b map[string]any) {
		if _, ok := b["cache_control"]; ok {
			out = append(out, name+"."+strconv.Itoa(i))
		}
	}
	for i, b := range doc.Tools {
		mark("tools", i, b)
	}
	for i, b := range doc.System {
		mark("system", i, b)
	}
	for i, m := range doc.Messages {
		for j, b := range m.Content {
			mark("messages."+strconv.Itoa(i), j, b)
		}
	}
	return out
}

func TestConversationWithToolUse(t *testing.T) {
	c, tr := scriptedClient(t, nil, sseStep(t, "conversation_tooluse.sse"), sseStep(t, "conversation_final.sse"))
	model := buildModel(t, c)
	tools := weatherTools(t)
	ctx := context.Background()

	req := conversational.Request{
		System:   conversational.Prompt{{Text: "You report the weather.", Cache: true}},
		Tools:    tools,
		Messages: []conversational.Message{userText("What is the weather in Lisbon?")},
	}
	var final *conversational.Response
	for range 3 {
		resp, err := conversational.Complete(ctx, model, req)
		if err != nil {
			t.Fatal(err)
		}
		if resp.Stop != conversational.StopToolUse {
			final = resp
			break
		}
		results, err := tools.Execute(ctx, resp.Message)
		if err != nil {
			t.Fatal(err)
		}
		req.Messages = append(markCached(req.Messages), resp.Message, results)
	}
	if final == nil {
		t.Fatal("the conversation did not end")
	}
	if got := final.Message.Content[0].(conversational.Text).Text; got != "It is sunny in Lisbon." {
		t.Errorf("final text = %q", got)
	}

	bodies := tr.Bodies()
	if len(bodies) != 2 {
		t.Fatalf("requests = %d, want 2", len(bodies))
	}
	var second struct {
		Messages []struct {
			Role    string           `json:"role"`
			Content []map[string]any `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(bodies[1], &second); err != nil {
		t.Fatal(err)
	}
	if len(second.Messages) != 3 {
		t.Fatalf("messages = %d, want 3", len(second.Messages))
	}
	assistant := second.Messages[1].Content
	if len(assistant) != 2 {
		t.Fatalf("assistant blocks = %v", assistant)
	}
	if think := assistant[0]; think["type"] != "thinking" || think["thinking"] != "I need the weather." || think["signature"] != "EqQB+/sig==" {
		t.Errorf("reasoning = %v", think)
	}
	if use := assistant[1]; use["type"] != "tool_use" || use["id"] != "toolu_1" || use["name"] != "weather" {
		t.Errorf("tool use = %v", use)
	}
	result := second.Messages[2].Content[0]
	if result["type"] != "tool_result" || result["tool_use_id"] != "toolu_1" {
		t.Fatalf("tool result = %v", result)
	}
	if inner, _ := result["content"].([]any); len(inner) != 1 || inner[0].(map[string]any)["text"] != "sunny in Lisbon" {
		t.Errorf("tool result content = %v", result["content"])
	}

	if got := breakpointBlocks(t, bodies[0]); len(got) != 2 || got[0] != "tools.0" || got[1] != "system.0" {
		t.Errorf("first request breakpoints = %v", got)
	}
	// Only the earlier turn is marked, so the breakpoint is on its text and the assistant turn follows it.
	if got := breakpointBlocks(t, bodies[1]); len(got) != 3 || got[0] != "tools.0" || got[1] != "system.0" || got[2] != "messages.0.0" {
		t.Errorf("second request breakpoints = %v", got)
	}
}
