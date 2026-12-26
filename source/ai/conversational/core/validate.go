package conversational

import (
	"fmt"

	"go.vipengele.org/ai/core"
)

// Validate checks the rules a conversation must satisfy before any provider sees it, and returns an *ai.Error of
// kind ai.InvalidRequest naming the first one broken.
//
//   - Messages holds at least one message, the first from the user, each with a known role. The last may be
//     an assistant message, which continues a paused turn.
//   - Every ToolUse of an assistant message is answered by a ToolResult in the message after it, when there
//     is one. A ToolResult appears only in a user message and only for a ToolUse of the message before it.
//   - A ToolUse appears only in an assistant message, and the ToolUse blocks of one message have distinct IDs.
//   - A ToolResult holds Text and Image only, none marked cacheable.
//   - In the Prompt, in the tools and in the content of the messages taken together, the cacheable items form
//     a leading run: one after an uncacheable item is invalid. Reasoning has no mark and never breaks the run.
//   - Tool names are unique.
//   - Every content block is one of the five value types: a pointer, a nil or any other implementation of
//     Content is invalid.
func (r Request) Validate() error {
	if err := r.System.Validate(); err != nil {
		return err
	}
	if err := r.check(); err != nil {
		return &ai.Error{Kind: ai.InvalidRequest, Err: ai.Printable(err)}
	}
	return nil
}

func (r Request) check() error {
	if err := r.checkTools(); err != nil {
		return err
	}
	if len(r.Messages) == 0 {
		return fmt.Errorf("no messages")
	}
	run := leadingRun{}
	for i, m := range r.Messages {
		switch m.Role {
		case ai.RoleUser, ai.RoleAssistant:
		default:
			return fmt.Errorf("message %d: unknown role", i)
		}
		if i == 0 && m.Role != ai.RoleUser {
			return fmt.Errorf("message 0: the first message is not from the user")
		}
		ids := map[string]bool{}
		for j, c := range m.Content {
			switch c.(type) {
			case ai.Reasoning:
			case ai.Text, ai.ToolUse, ai.ToolResult, ai.Image:
				if u, ok := c.(ai.ToolUse); ok {
					if m.Role != ai.RoleAssistant {
						return fmt.Errorf("message %d content %d: a tool use is outside an assistant message", i, j)
					}
					if ids[u.ID] {
						return fmt.Errorf("message %d content %d: a tool use repeats the ID of an earlier one", i, j)
					}
					ids[u.ID] = true
				}
				if err := run.next(ai.IsCacheable(c)); err != nil {
					return fmt.Errorf("message %d content %d: %w", i, j, err)
				}
			default:
				return fmt.Errorf("message %d content %d: unknown content type", i, j)
			}
		}
		var prev *ai.Message
		if i > 0 {
			prev = &r.Messages[i-1]
		}
		if err := checkToolPairs(prev, m); err != nil {
			return fmt.Errorf("message %d: %w", i, err)
		}
		if err := checkNested(m); err != nil {
			return fmt.Errorf("message %d: %w", i, err)
		}
	}
	return nil
}

func (r Request) checkTools() error {
	run := leadingRun{}
	seen := map[string]bool{}
	for i, s := range r.Tools.Specs() {
		if seen[s.Name] {
			return fmt.Errorf("tool %d: duplicate name %q", i, s.Name)
		}
		seen[s.Name] = true
		if err := run.next(!s.Uncached); err != nil {
			return fmt.Errorf("tool %d: %w", i, err)
		}
	}
	return nil
}

// checkToolPairs checks m against the message before it: each ToolResult answers one ToolUse of prev, once,
// in a user message, and a user message following an assistant one answers all of its ToolUse blocks.
func checkToolPairs(prev *ai.Message, m ai.Message) error {
	uses := map[string]bool{}
	if prev != nil && prev.Role == ai.RoleAssistant {
		for _, c := range prev.Content {
			if u, ok := c.(ai.ToolUse); ok {
				uses[u.ID] = true
			}
		}
	}
	answered := map[string]bool{}
	for j, c := range m.Content {
		res, ok := c.(ai.ToolResult)
		if !ok {
			continue
		}
		switch {
		case m.Role != ai.RoleUser:
			return fmt.Errorf("content %d: a tool result is outside a user message", j)
		case !uses[res.ToolUseID]:
			return fmt.Errorf("content %d: a tool result answers no tool use of the message before", j)
		case answered[res.ToolUseID]:
			return fmt.Errorf("content %d: a tool use is answered twice", j)
		}
		answered[res.ToolUseID] = true
	}
	if len(answered) != len(uses) {
		return fmt.Errorf("a tool use of the message before is not answered")
	}
	return nil
}

// checkNested checks that a ToolResult holds only unmarked Text and Image.
func checkNested(m ai.Message) error {
	for j, c := range m.Content {
		res, ok := c.(ai.ToolResult)
		if !ok {
			continue
		}
		for _, n := range res.Content {
			switch n.(type) {
			case ai.Text, ai.Image:
			default:
				return fmt.Errorf("content %d: a tool result holds content other than text and images", j)
			}
			if ai.IsCacheable(n) {
				return fmt.Errorf("content %d: a tool result holds cacheable content", j)
			}
		}
	}
	return nil
}

// leadingRun tracks that cacheable items come before every uncacheable one.
type leadingRun struct{ ended bool }

func (l *leadingRun) next(cacheable bool) error {
	if !cacheable {
		l.ended = true
		return nil
	}
	if l.ended {
		return fmt.Errorf("a cacheable item follows an uncacheable one")
	}
	return nil
}
