package anthropic

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"go.vipengele.org/ai/conversational/core"
)

// testSettings are the settings Build yields for model m with 4096 max tokens.
func testSettings() settings {
	return settings{model: "m", maxTokens: 4096, cacheTTL: cacheTTL5m}
}

// body returns the serialized request body of req mapped with s.
func body(t *testing.T, s settings, req conversational.Request) []byte {
	t.Helper()
	p, err := s.params(req)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// decoded returns the serialized request body of req mapped with s, decoded into generic values.
func decoded(t *testing.T, s settings, req conversational.Request) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(body(t, s, req), &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

// path walks doc through object keys and list indexes.
func path(t *testing.T, doc any, keys ...any) any {
	t.Helper()
	for _, k := range keys {
		switch k := k.(type) {
		case string:
			m, ok := doc.(map[string]any)
			if !ok {
				t.Fatalf("at %v: not an object", k)
			}
			doc = m[k]
		case int:
			l, ok := doc.([]any)
			if !ok || k >= len(l) {
				t.Fatalf("at %d: not a list that long", k)
			}
			doc = l[k]
		}
	}
	return doc
}

type cityInput struct {
	City string `json:"city" description:"the city"`
	Days int    `json:"days,omitempty"`
}

func newTool(t *testing.T, name string) conversational.Tool {
	t.Helper()
	tool, err := conversational.NewTool(name, "Tool "+name+".",
		func(context.Context, cityInput) (conversational.Result, error) { return conversational.Result{}, nil })
	if err != nil {
		t.Fatal(err)
	}
	return tool
}

func toolSet(t *testing.T, tools ...conversational.Tool) conversational.ToolSet {
	t.Helper()
	set, err := conversational.NewToolSet(tools...)
	if err != nil {
		t.Fatal(err)
	}
	return set
}

func userText(text string) conversational.Message {
	return conversational.Message{Role: conversational.RoleUser, Content: []conversational.Content{conversational.Text{Text: text}}}
}

func TestParamsSettings(t *testing.T) {
	temp := 0.25
	req := conversational.Request{Messages: []conversational.Message{userText("hi")}}

	s := testSettings()
	s.temperature = &temp
	doc := decoded(t, s, req)
	if doc["model"] != "m" || doc["max_tokens"] != 4096.0 || doc["temperature"] != 0.25 {
		t.Errorf("body = %v", doc)
	}
	if _, ok := doc["thinking"]; ok {
		t.Errorf("thinking = %v, want none", doc["thinking"])
	}

	s = testSettings()
	s.thinking, s.budget = thinkingBudget, 2048
	doc = decoded(t, s, req)
	if _, ok := doc["temperature"]; ok {
		t.Errorf("temperature = %v, want none", doc["temperature"])
	}
	want := map[string]any{"type": "enabled", "budget_tokens": 2048.0}
	if !reflect.DeepEqual(doc["thinking"], want) {
		t.Errorf("thinking = %v, want %v", doc["thinking"], want)
	}
}

// TestParamsThinkingModes checks the thinking field each settings value sends, through New: the field is
// left out only when the setting is absent, so the provider's default for the model applies only then.
func TestParamsThinkingModes(t *testing.T) {
	c, _ := scriptedClient(t, nil)
	req := conversational.Request{Messages: []conversational.Message{userText("hi")}}
	tests := []struct {
		name     string
		settings string
		want     string
	}{
		{"unset", "model=claude-haiku-5-5;max_tokens=4096", ""},
		{"off", "model=claude-haiku-5-5;max_tokens=4096;thinking=0", `{"type":"disabled"}`},
		{"adaptive", "model=claude-haiku-5-5;max_tokens=4096;thinking=adaptive", `{"type":"adaptive"}`},
		{"budget", "model=claude-haiku-5-5;max_tokens=4096;thinking=1024", `{"budget_tokens":1024,"type":"enabled"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, err := New(c, testKey, tt.settings)
			if err != nil {
				t.Fatal(err)
			}
			var doc map[string]json.RawMessage
			if err := json.Unmarshal(body(t, m.(*anthropicModel).settings, req), &doc); err != nil {
				t.Fatal(err)
			}
			got, ok := doc["thinking"]
			if tt.want == "" {
				if ok {
					t.Errorf("thinking = %s, want none", got)
				}
				return
			}
			if !ok {
				t.Fatalf("thinking missing, want %s", tt.want)
			}
			var gotV, wantV any
			if err := json.Unmarshal(got, &gotV); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(tt.want), &wantV); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(gotV, wantV) {
				t.Errorf("thinking = %s, want %s", got, tt.want)
			}
		})
	}
}

func TestParamsMessages(t *testing.T) {
	req := conversational.Request{
		System: conversational.Prompt{{Text: "be brief"}, {Text: "be kind"}},
		Messages: []conversational.Message{
			userText("hi"),
			{Role: conversational.RoleAssistant, Content: []conversational.Content{
				conversational.Text{Text: "looking"},
				conversational.ToolUse{ID: "call-1", Name: "weather", Input: json.RawMessage(`{"city":"Lisbon"}`)},
				conversational.ToolUse{ID: "call-2", Name: "weather"},
			}},
		},
	}
	doc := decoded(t, testSettings(), req)
	want := []any{
		map[string]any{"type": "text", "text": "be brief"},
		map[string]any{"type": "text", "text": "be kind"},
	}
	if !reflect.DeepEqual(doc["system"], want) {
		t.Errorf("system = %v, want %v", doc["system"], want)
	}
	if r := path(t, doc, "messages", 0, "role"); r != "user" {
		t.Errorf("role 0 = %v", r)
	}
	if r := path(t, doc, "messages", 1, "role"); r != "assistant" {
		t.Errorf("role 1 = %v", r)
	}
	use := path(t, doc, "messages", 1, "content", 1)
	wantUse := map[string]any{"type": "tool_use", "id": "call-1", "name": "weather", "input": map[string]any{"city": "Lisbon"}}
	if !reflect.DeepEqual(use, wantUse) {
		t.Errorf("tool use = %v, want %v", use, wantUse)
	}
	if in := path(t, doc, "messages", 1, "content", 2, "input"); !reflect.DeepEqual(in, map[string]any{}) {
		t.Errorf("empty input = %v, want {}", in)
	}
}

func TestParamsTools(t *testing.T) {
	tool := newTool(t, "weather")
	req := conversational.Request{Tools: toolSet(t, tool), Messages: []conversational.Message{userText("hi")}}
	doc := decoded(t, testSettings(), req)

	got := path(t, doc, "tools", 0)
	var schema map[string]any
	if err := json.Unmarshal(tool.Spec().Schema(), &schema); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"name": "weather", "description": "Tool weather.", "input_schema": schema,
		"cache_control": map[string]any{"type": "ephemeral", "ttl": "5m"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("tool = %v, want %v", got, want)
	}
	if b := body(t, testSettings(), req); !bytes.Contains(b, tool.Spec().Schema()) {
		t.Errorf("body %s does not carry the schema verbatim", b)
	}

	// The tools are the first prefix the provider caches, so their bytes are the same on every request.
	first := body(t, testSettings(), req)
	for range 20 {
		if b := body(t, testSettings(), req); !bytes.Equal(b, first) {
			t.Fatalf("body differs between mappings:\n%s\n%s", first, b)
		}
	}
}

func TestParamsImage(t *testing.T) {
	data := []byte{0x89, 'P', 'N', 'G', 0, 1, 2}
	req := conversational.Request{Messages: []conversational.Message{{Role: conversational.RoleUser, Content: []conversational.Content{
		conversational.Image{MediaType: "image/png", Data: data},
	}}}}
	got := path(t, decoded(t, testSettings(), req), "messages", 0, "content", 0)
	want := map[string]any{"type": "image", "source": map[string]any{
		"type": "base64", "media_type": "image/png", "data": base64.StdEncoding.EncodeToString(data),
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("image = %v, want %v", got, want)
	}
}

func TestParamsToolResult(t *testing.T) {
	data := []byte("gif")
	req := conversational.Request{Messages: []conversational.Message{
		userText("hi"),
		{Role: conversational.RoleAssistant, Content: []conversational.Content{
			conversational.ToolUse{ID: "a", Name: "weather", Input: json.RawMessage(`{}`)},
			conversational.ToolUse{ID: "b", Name: "weather", Input: json.RawMessage(`{}`)},
		}},
		{Role: conversational.RoleUser, Content: []conversational.Content{
			conversational.ToolResult{ToolUseID: "a", IsError: true, Content: []conversational.Content{conversational.Text{Text: "failed"}}},
			conversational.ToolResult{ToolUseID: "b", Content: []conversational.Content{conversational.Image{MediaType: "image/gif", Data: data}}},
		}},
	}}
	doc := decoded(t, testSettings(), req)
	wantErr := map[string]any{"type": "tool_result", "tool_use_id": "a", "is_error": true, "content": []any{
		map[string]any{"type": "text", "text": "failed"},
	}}
	if got := path(t, doc, "messages", 2, "content", 0); !reflect.DeepEqual(got, wantErr) {
		t.Errorf("error result = %v, want %v", got, wantErr)
	}
	wantOK := map[string]any{"type": "tool_result", "tool_use_id": "b", "content": []any{
		map[string]any{"type": "image", "source": map[string]any{
			"type": "base64", "media_type": "image/gif", "data": base64.StdEncoding.EncodeToString(data),
		}},
	}}
	if got := path(t, doc, "messages", 2, "content", 1); !reflect.DeepEqual(got, wantOK) {
		t.Errorf("result = %v, want %v", got, wantOK)
	}
}

func TestParamsReturnsThinkingUnchanged(t *testing.T) {
	const signature = "EqQBCkgIARABGAIiQL+/9xZ3k+aB/c=="
	const thinking = "  Let me think: <a> & \"b\"\n\tthen c.  "
	req := conversational.Request{Messages: []conversational.Message{
		userText("hi"),
		{Role: conversational.RoleAssistant, Content: []conversational.Content{
			conversational.Reasoning{Text: thinking, Opaque: []byte(signature)},
			conversational.Text{Text: "answer"},
		}},
		userText("more"),
	}}
	b := body(t, testSettings(), req)
	if !bytes.Contains(b, []byte(`"signature":"`+signature+`"`)) {
		t.Errorf("body %s does not carry the signature verbatim", b)
	}
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"type": "thinking", "thinking": thinking, "signature": signature}
	if got := path(t, doc, "messages", 1, "content", 0); !reflect.DeepEqual(got, want) {
		t.Errorf("thinking block = %v, want %v", got, want)
	}
}

// unknownContent is a Content no mapping knows; it embeds a real one to satisfy the sealed interface.
type unknownContent struct{ conversational.Text }

func TestParamsInvalid(t *testing.T) {
	msg := func(c conversational.Content) []conversational.Message {
		return []conversational.Message{{Role: conversational.RoleUser, Content: []conversational.Content{c}}}
	}
	tests := []struct {
		name string
		req  conversational.Request
		want string
	}{
		{"unknown role", conversational.Request{Messages: []conversational.Message{{Role: "system"}}}, "message 0: unknown role"},
		{"unknown content", conversational.Request{Messages: msg(unknownContent{conversational.Text{Text: "secret"}})}, "message 0 content 0: unknown content type"},
		{"pointer content", conversational.Request{Messages: msg(&conversational.Text{Text: "secret"})}, "unknown content type"},
		{"reasoning without signature", conversational.Request{Messages: msg(conversational.Reasoning{Text: "secret"})}, "no signature"},
		{"signature not UTF-8", conversational.Request{Messages: msg(conversational.Reasoning{Text: "secret", Opaque: []byte{0xff}})}, "not UTF-8"},
		{"image media type", conversational.Request{Messages: msg(conversational.Image{MediaType: "image/bmp", Data: []byte("secret")})}, "media type"},
		{"tool result content", conversational.Request{Messages: msg(conversational.ToolResult{
			ToolUseID: "a", Content: []conversational.Content{conversational.Reasoning{Text: "secret", Opaque: []byte("s")}},
		})}, "tool result content 0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := testSettings().params(tt.req)
			var ce *conversational.Error
			if !errors.As(err, &ce) || ce.Kind != conversational.InvalidRequest {
				t.Fatalf("err = %v, want an InvalidRequest", err)
			}
			cause := errors.Unwrap(err).Error()
			if !bytes.Contains([]byte(cause), []byte(tt.want)) {
				t.Errorf("cause = %q, want it to contain %q", cause, tt.want)
			}
			if bytes.Contains([]byte(cause), []byte("secret")) || bytes.Contains([]byte(err.Error()), []byte("secret")) {
				t.Errorf("error %q quotes the content", cause)
			}
		})
	}
}

func TestParamsDropsEmptyText(t *testing.T) {
	req := conversational.Request{
		System: conversational.Prompt{{Text: ""}, {Text: " \t"}, {Text: "sys"}},
		Messages: []conversational.Message{
			userText("hi"),
			{Role: conversational.RoleAssistant, Content: []conversational.Content{
				conversational.Text{},
				conversational.Text{Text: "\n\n"},
				conversational.ToolUse{ID: "a", Name: "weather", Input: json.RawMessage(`{}`)},
			}},
			{Role: conversational.RoleUser, Content: []conversational.Content{
				conversational.ToolResult{ToolUseID: "a", Content: []conversational.Content{
					conversational.Text{}, conversational.Text{Text: "\n"}, conversational.Text{Text: "ok"},
				}},
			}},
		},
	}
	doc := decoded(t, testSettings(), req)
	if got := path(t, doc, "system"); len(got.([]any)) != 1 {
		t.Errorf("system = %v, want only the non-empty text", got)
	}
	content := path(t, doc, "messages", 1, "content").([]any)
	if len(content) != 1 || path(t, content, 0, "type") != "tool_use" {
		t.Errorf("assistant content = %v, want only the tool_use", content)
	}
	result := path(t, doc, "messages", 2, "content", 0, "content").([]any)
	if len(result) != 1 || path(t, result, 0, "text") != "ok" {
		t.Errorf("tool result content = %v, want only the non-empty text", result)
	}
}

func TestParamsRefusesMessageWithOnlyEmptyText(t *testing.T) {
	_, err := testSettings().params(conversational.Request{Messages: []conversational.Message{userText("")}})
	var ce *conversational.Error
	if !errors.As(err, &ce) || ce.Kind != conversational.InvalidRequest {
		t.Fatalf("err = %v, want an InvalidRequest", err)
	}
	if !bytes.Contains([]byte(errors.Unwrap(err).Error()), []byte("message 0: no content")) {
		t.Errorf("err = %v, want it to name the message", err)
	}
}

// toolTurn is a request whose last user message, answering tool uses "a" and "b", holds content.
func toolTurn(content ...conversational.Content) conversational.Request {
	return conversational.Request{Messages: []conversational.Message{
		userText("hi"),
		{Role: conversational.RoleAssistant, Content: []conversational.Content{
			conversational.ToolUse{ID: "a", Name: "weather", Input: json.RawMessage(`{}`)},
			conversational.ToolUse{ID: "b", Name: "weather", Input: json.RawMessage(`{}`)},
		}},
		{Role: conversational.RoleUser, Content: content},
	}}
}

func result(id, text string) conversational.ToolResult {
	return conversational.ToolResult{ToolUseID: id, Content: []conversational.Content{conversational.Text{Text: text}}}
}

func TestParamsRefusesToolResultAfterOtherContent(t *testing.T) {
	_, err := testSettings().params(toolTurn(conversational.Text{Text: "secret"}, result("a", "secret")))
	var ce *conversational.Error
	if !errors.As(err, &ce) || ce.Kind != conversational.InvalidRequest {
		t.Fatalf("err = %v, want an InvalidRequest", err)
	}
	cause := errors.Unwrap(err).Error()
	if want := "message 2 content 1: a tool result follows other content"; !bytes.Contains([]byte(cause), []byte(want)) {
		t.Errorf("cause = %q, want it to contain %q", cause, want)
	}
	if bytes.Contains([]byte(cause), []byte("secret")) || bytes.Contains([]byte(err.Error()), []byte("secret")) {
		t.Errorf("error %q quotes the content", cause)
	}
}

func TestParamsKeepsToolResultsFirst(t *testing.T) {
	tests := []struct {
		name    string
		content []conversational.Content
		want    []string
	}{
		{"result then text", []conversational.Content{result("a", "ok"), conversational.Text{Text: "more"}}, []string{"tool_result", "text"}},
		{"blank text then result", []conversational.Content{conversational.Text{Text: " \n"}, result("a", "ok")}, []string{"tool_result"}},
		{"results then text", []conversational.Content{result("a", "ok"), result("b", "ok"), conversational.Text{Text: "more"}}, []string{"tool_result", "tool_result", "text"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			content := path(t, decoded(t, testSettings(), toolTurn(tt.content...)), "messages", 2, "content").([]any)
			var got []string
			for k := range content {
				got = append(got, path(t, content, k, "type").(string))
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("content types = %v, want %v", got, tt.want)
			}
		})
	}
}
