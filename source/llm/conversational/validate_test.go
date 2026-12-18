package conversational

import (
	"errors"
	"strings"
	"testing"
)

func user(c ...Content) Message      { return Message{Role: RoleUser, Content: c} }
func assistant(c ...Content) Message { return Message{Role: RoleAssistant, Content: c} }

func TestValidate(t *testing.T) {
	use := func(id string) ToolUse { return ToolUse{ID: id, Name: "t"} }
	res := func(id string) ToolResult { return ToolResult{ToolUseID: id} }

	tests := []struct {
		name string
		req  Request
		bad  string // substring of the rule text; empty means valid
	}{
		{"one user message", Request{Messages: []Message{user(Text{Text: "hi"})}}, ""},
		{"no messages", Request{}, "no messages"},
		{"unknown role", Request{Messages: []Message{{Role: "system"}}}, "unknown role"},
		{"empty role", Request{Messages: []Message{{}}}, "unknown role"},
		{"first from assistant", Request{Messages: []Message{assistant()}}, "first message"},
		{"continuation ends on assistant", Request{Messages: []Message{user(Text{}), assistant(Text{})}}, ""},
		{"tool use answered", Request{Messages: []Message{
			user(Text{}), assistant(use("a"), use("b")), user(res("b"), res("a")), assistant(Text{}),
		}}, ""},
		{"tool use last and unanswered", Request{Messages: []Message{user(Text{}), assistant(use("a"))}}, ""},
		{"tool use unanswered", Request{Messages: []Message{
			user(Text{}), assistant(use("a"), use("b")), user(res("a")),
		}}, "not answered"},
		{"tool use followed by assistant", Request{Messages: []Message{
			user(Text{}), assistant(use("a")), assistant(Text{}),
		}}, "not answered"},
		{"tool result for unknown use", Request{Messages: []Message{
			user(Text{}), assistant(use("a")), user(res("a"), res("z")),
		}}, "answers no tool use"},
		{"tool result in first message", Request{Messages: []Message{user(res("a"))}}, "answers no tool use"},
		{"tool result answered twice", Request{Messages: []Message{
			user(Text{}), assistant(use("a")), user(res("a"), res("a")),
		}}, "answered twice"},
		{"tool result in assistant message", Request{Messages: []Message{
			user(Text{}), assistant(use("a")), user(res("a")), assistant(res("a")),
		}}, "outside a user message"},
		{"tool result for a use two messages back", Request{Messages: []Message{
			user(Text{}), assistant(use("a")), user(res("a")), assistant(Text{}), user(res("a")),
		}}, "answers no tool use"},
		{"tool use in user message", Request{Messages: []Message{user(use("a"))}}, "outside an assistant message"},
		{"duplicate tool use ids", Request{Messages: []Message{
			user(Text{}), assistant(use("a"), Text{}, use("a")),
		}}, "message 1 content 2: a tool use repeats"},
		{"prompt leading run", Request{System: Prompt{{Cache: true}, {Cache: true}, {}}}, "no messages"},
		{"prompt run broken", Request{
			System:   Prompt{{Cache: true}, {}, {Cache: true}},
			Messages: []Message{user(Text{})},
		}, "system block 2"},
		{"messages leading run across messages", Request{Messages: []Message{
			user(Text{Cache: true}), assistant(Text{Cache: true}), user(Text{}),
		}}, ""},
		{"messages run broken in a message", Request{Messages: []Message{
			user(Text{}, Image{Cache: true}),
		}}, "message 0 content 1"},
		{"messages run broken across messages", Request{Messages: []Message{
			user(Text{}), assistant(Text{Cache: true}),
		}}, "message 1 content 0"},
		{"reasoning does not break the run", Request{Messages: []Message{
			user(Text{Cache: true}), assistant(Reasoning{}, Text{Cache: true}),
		}}, ""},
		{"reasoning after an uncached item is not an error", Request{Messages: []Message{
			user(Text{}), assistant(Reasoning{}, Text{}),
		}}, ""},
		{"tool use and result are cacheable", Request{Messages: []Message{
			user(Text{Cache: true}), assistant(ToolUse{ID: "a", Cache: true}), user(ToolResult{ToolUseID: "a", Cache: true}),
		}}, ""},
		{"nested text and image", Request{Messages: []Message{
			user(Text{}), assistant(use("a")), user(ToolResult{ToolUseID: "a", Content: []Content{Text{}, Image{}}}),
		}}, ""},
		{"nested reasoning", Request{Messages: []Message{
			user(Text{}), assistant(use("a")), user(ToolResult{ToolUseID: "a", Content: []Content{Reasoning{}}}),
		}}, "other than text and images"},
		{"nested tool use", Request{Messages: []Message{
			user(Text{}), assistant(use("a")), user(ToolResult{ToolUseID: "a", Content: []Content{use("b")}}),
		}}, "other than text and images"},
		{"nested cacheable", Request{Messages: []Message{
			user(Text{}), assistant(use("a")), user(ToolResult{ToolUseID: "a", Content: []Content{Text{Cache: true}}}),
		}}, "cacheable content"},
		{"unique tool names", Request{
			Tools:    newToolSet(ToolSpec{Name: "a"}, ToolSpec{Name: "b"}),
			Messages: []Message{user(Text{})},
		}, ""},
		{"duplicate tool names", Request{
			Tools:    newToolSet(ToolSpec{Name: "a"}, ToolSpec{Name: "a"}),
			Messages: []Message{user(Text{})},
		}, "duplicate name"},
		{"nil content", Request{Messages: []Message{user(nil)}}, "unknown content type"},
		{"pointer text", Request{Messages: []Message{user(&Text{})}}, "unknown content type"},
		{"pointer tool result", Request{
			Messages: []Message{user(Text{}), assistant(use("a")), user(&ToolResult{ToolUseID: "a"})},
		}, "unknown content type"},
		{"uncached tool then cached", Request{
			Tools:    newToolSet(ToolSpec{Name: "a", Uncached: true}, ToolSpec{Name: "b"}),
			Messages: []Message{user(Text{})},
		}, "tool 1"},
		{"cached tool then uncached", Request{
			Tools:    newToolSet(ToolSpec{Name: "a"}, ToolSpec{Name: "b", Uncached: true}),
			Messages: []Message{user(Text{})},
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
			var e *Error
			if !errors.As(err, &e) || e.Kind != InvalidRequest {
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
	err := Request{Messages: []Message{user(Text{Text: secret}), assistant(Text{Text: secret, Cache: true})}}.Validate()
	if err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("Validate() = %v, want an error without content", err)
	}
}

func TestValidateErrorCarriesNoToolUseID(t *testing.T) {
	const id = "secret-id"
	const other = "unmatched-secret-id"
	use := ToolUse{ID: id, Name: "t"}
	for name, tc := range map[string]struct {
		msgs []Message
		want string
	}{
		"unanswered result": {[]Message{user(Text{}), assistant(use), user(ToolResult{ToolUseID: id}, ToolResult{ToolUseID: other})}, "answers no tool use"},
		"answered twice":    {[]Message{user(Text{}), assistant(use), user(ToolResult{ToolUseID: id}, ToolResult{ToolUseID: id})}, "answered twice"},
		"nested content":    {[]Message{user(Text{}), assistant(use), user(ToolResult{ToolUseID: id, Content: []Content{Reasoning{}}})}, "other than text and images"},
		"nested cacheable":  {[]Message{user(Text{}), assistant(use), user(ToolResult{ToolUseID: id, Content: []Content{Text{Cache: true}}})}, "holds cacheable content"},
		"duplicate use":     {[]Message{user(Text{}), assistant(use, use)}, "repeats the ID"},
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
