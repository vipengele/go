package conversational

import (
	"errors"
	"strings"
	"testing"

	"go.vipengele.org/ai/core"
)

func user(c ...ai.Content) ai.Message      { return ai.Message{Role: ai.RoleUser, Content: c} }
func assistant(c ...ai.Content) ai.Message { return ai.Message{Role: ai.RoleAssistant, Content: c} }

func TestValidate(t *testing.T) {
	use := func(id string) ai.ToolUse { return ai.ToolUse{ID: id, Name: "t"} }
	res := func(id string) ai.ToolResult { return ai.ToolResult{ToolUseID: id} }

	tests := []struct {
		name string
		req  Request
		bad  string // substring of the rule text; empty means valid
	}{
		{"one user message", Request{Messages: []ai.Message{user(ai.Text{Text: "hi"})}}, ""},
		{"no messages", Request{}, "no messages"},
		{"unknown role", Request{Messages: []ai.Message{{Role: "system"}}}, "unknown role"},
		{"empty role", Request{Messages: []ai.Message{{}}}, "unknown role"},
		{"first from assistant", Request{Messages: []ai.Message{assistant()}}, "first message"},
		{"continuation ends on assistant", Request{Messages: []ai.Message{user(ai.Text{}), assistant(ai.Text{})}}, ""},
		{"tool use answered", Request{Messages: []ai.Message{
			user(ai.Text{}), assistant(use("a"), use("b")), user(res("b"), res("a")), assistant(ai.Text{}),
		}}, ""},
		{"tool use last and unanswered", Request{Messages: []ai.Message{user(ai.Text{}), assistant(use("a"))}}, ""},
		{"tool use unanswered", Request{Messages: []ai.Message{
			user(ai.Text{}), assistant(use("a"), use("b")), user(res("a")),
		}}, "not answered"},
		{"tool use followed by assistant", Request{Messages: []ai.Message{
			user(ai.Text{}), assistant(use("a")), assistant(ai.Text{}),
		}}, "not answered"},
		{"tool result for unknown use", Request{Messages: []ai.Message{
			user(ai.Text{}), assistant(use("a")), user(res("a"), res("z")),
		}}, "answers no tool use"},
		{"tool result in first message", Request{Messages: []ai.Message{user(res("a"))}}, "answers no tool use"},
		{"tool result answered twice", Request{Messages: []ai.Message{
			user(ai.Text{}), assistant(use("a")), user(res("a"), res("a")),
		}}, "answered twice"},
		{"tool result in assistant message", Request{Messages: []ai.Message{
			user(ai.Text{}), assistant(use("a")), user(res("a")), assistant(res("a")),
		}}, "outside a user message"},
		{"tool result for a use two messages back", Request{Messages: []ai.Message{
			user(ai.Text{}), assistant(use("a")), user(res("a")), assistant(ai.Text{}), user(res("a")),
		}}, "answers no tool use"},
		{"tool use in user message", Request{Messages: []ai.Message{user(use("a"))}}, "outside an assistant message"},
		{"duplicate tool use ids", Request{Messages: []ai.Message{
			user(ai.Text{}), assistant(use("a"), ai.Text{}, use("a")),
		}}, "message 1 content 2: a tool use repeats"},
		{"prompt leading run", Request{System: ai.Prompt{{Cache: true}, {Cache: true}, {}}}, "no messages"},
		{"prompt run broken", Request{
			System:   ai.Prompt{{Cache: true}, {}, {Cache: true}},
			Messages: []ai.Message{user(ai.Text{})},
		}, "system block 2"},
		{"messages leading run across messages", Request{Messages: []ai.Message{
			user(ai.Text{Cache: true}), assistant(ai.Text{Cache: true}), user(ai.Text{}),
		}}, ""},
		{"messages run broken in a message", Request{Messages: []ai.Message{
			user(ai.Text{}, ai.Image{Cache: true}),
		}}, "message 0 content 1"},
		{"messages run broken across messages", Request{Messages: []ai.Message{
			user(ai.Text{}), assistant(ai.Text{Cache: true}),
		}}, "message 1 content 0"},
		{"reasoning does not break the run", Request{Messages: []ai.Message{
			user(ai.Text{Cache: true}), assistant(ai.Reasoning{}, ai.Text{Cache: true}),
		}}, ""},
		{"reasoning after an uncached item is not an error", Request{Messages: []ai.Message{
			user(ai.Text{}), assistant(ai.Reasoning{}, ai.Text{}),
		}}, ""},
		{"tool use and result are cacheable", Request{Messages: []ai.Message{
			user(ai.Text{Cache: true}), assistant(ai.ToolUse{ID: "a", Cache: true}), user(ai.ToolResult{ToolUseID: "a", Cache: true}),
		}}, ""},
		{"nested text and image", Request{Messages: []ai.Message{
			user(ai.Text{}), assistant(use("a")), user(ai.ToolResult{ToolUseID: "a", Content: []ai.Content{ai.Text{}, ai.Image{}}}),
		}}, ""},
		{"nested reasoning", Request{Messages: []ai.Message{
			user(ai.Text{}), assistant(use("a")), user(ai.ToolResult{ToolUseID: "a", Content: []ai.Content{ai.Reasoning{}}}),
		}}, "other than text and images"},
		{"nested tool use", Request{Messages: []ai.Message{
			user(ai.Text{}), assistant(use("a")), user(ai.ToolResult{ToolUseID: "a", Content: []ai.Content{use("b")}}),
		}}, "other than text and images"},
		{"nested cacheable", Request{Messages: []ai.Message{
			user(ai.Text{}), assistant(use("a")), user(ai.ToolResult{ToolUseID: "a", Content: []ai.Content{ai.Text{Cache: true}}}),
		}}, "cacheable content"},
		{"unique tool names", Request{
			Tools:    newToolSet(ToolSpec{Name: "a"}, ToolSpec{Name: "b"}),
			Messages: []ai.Message{user(ai.Text{})},
		}, ""},
		{"duplicate tool names", Request{
			Tools:    newToolSet(ToolSpec{Name: "a"}, ToolSpec{Name: "a"}),
			Messages: []ai.Message{user(ai.Text{})},
		}, "duplicate name"},
		{"nil content", Request{Messages: []ai.Message{user(nil)}}, "unknown content type"},
		{"pointer text", Request{Messages: []ai.Message{user(&ai.Text{})}}, "unknown content type"},
		{"pointer tool result", Request{
			Messages: []ai.Message{user(ai.Text{}), assistant(use("a")), user(&ai.ToolResult{ToolUseID: "a"})},
		}, "unknown content type"},
		{"uncached tool then cached", Request{
			Tools:    newToolSet(ToolSpec{Name: "a", Uncached: true}, ToolSpec{Name: "b"}),
			Messages: []ai.Message{user(ai.Text{})},
		}, "tool 1"},
		{"cached tool then uncached", Request{
			Tools:    newToolSet(ToolSpec{Name: "a"}, ToolSpec{Name: "b", Uncached: true}),
			Messages: []ai.Message{user(ai.Text{})},
		}, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.req.Validate()
			if tc.bad == "" {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				return
			}
			var e *ai.Error
			if !errors.As(err, &e) || e.Kind != ai.InvalidRequest {
				t.Fatalf("Validate() = %v, want *Error of kind InvalidRequest", err)
			}
			if !strings.Contains(err.Error(), tc.bad) {
				t.Fatalf("Validate() = %q, want it to mention %q", err, tc.bad)
			}
		})
	}
}

func TestValidateErrorCarriesNoContent(t *testing.T) {
	secret := "the-secret-prompt"
	err := Request{Messages: []ai.Message{user(ai.Text{Text: secret}), assistant(ai.Text{Text: secret, Cache: true})}}.Validate()
	if err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("Validate() = %v, want an error without content", err)
	}
}

func TestValidateErrorCarriesNoToolUseID(t *testing.T) {
	const id = "secret-id"
	const other = "unmatched-secret-id"
	use := ai.ToolUse{ID: id, Name: "t"}
	for name, tc := range map[string]struct {
		msgs []ai.Message
		want string
	}{
		"unanswered result": {[]ai.Message{user(ai.Text{}), assistant(use), user(ai.ToolResult{ToolUseID: id}, ai.ToolResult{ToolUseID: other})}, "answers no tool use"},
		"answered twice":    {[]ai.Message{user(ai.Text{}), assistant(use), user(ai.ToolResult{ToolUseID: id}, ai.ToolResult{ToolUseID: id})}, "answered twice"},
		"nested content":    {[]ai.Message{user(ai.Text{}), assistant(use), user(ai.ToolResult{ToolUseID: id, Content: []ai.Content{ai.Reasoning{}}})}, "other than text and images"},
		"nested cacheable":  {[]ai.Message{user(ai.Text{}), assistant(use), user(ai.ToolResult{ToolUseID: id, Content: []ai.Content{ai.Text{Cache: true}}})}, "holds cacheable content"},
		"duplicate use":     {[]ai.Message{user(ai.Text{}), assistant(use, use)}, "repeats the ID"},
	} {
		t.Run(name, func(t *testing.T) {
			err := Request{Messages: tc.msgs}.Validate()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Validate() = %v, want an error containing %q", err, tc.want)
			}
			if strings.Contains(err.Error(), id) || strings.Contains(err.Error(), other) {
				t.Fatalf("Validate() = %q, want an error without the tool use ID", err)
			}
		})
	}
}

func TestValidateErrorText(t *testing.T) {
	err := Request{Messages: []ai.Message{{Role: "system"}}}.Validate()
	if want := "ai: invalid_request: message 0: unknown role"; err == nil || err.Error() != want {
		t.Fatalf("Validate() = %v, want %q", err, want)
	}
}
