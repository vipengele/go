package conversational

import "context"

// Execute runs every ToolUse of the assistant message at once, each in a goroutine of its own, and returns
// the user message that answers them: one ToolResult per ToolUse, in the order of the tool uses.
//
// A tool that fails reaches the model, not the caller: an unknown tool name, input that does not decode, a
// handler error (the result holds the error's text) and a handler panic (the result says only that the tool
// panicked) each become a ToolResult with IsError set.
//
// When ctx is done before every tool has answered, Execute returns ctx.Err() at once, with no message. The
// handlers receive ctx; one that ignores it keeps running after Execute returns, and stopping it is the
// handler's affair. Its result is discarded, and its goroutine ends when the handler does.
//
// A message that is not from the assistant or holds no ToolUse is an *Error of kind InvalidRequest.
func (s ToolSet) Execute(ctx context.Context, assistant Message) (Message, error) {
	var uses []ToolUse
	for _, c := range assistant.Content {
		if u, ok := c.(ToolUse); ok {
			uses = append(uses, u)
		}
	}
	switch {
	case assistant.Role != RoleAssistant:
		return Message{}, &Error{Kind: InvalidRequest, Err: invalidError("tools run from an assistant message only")}
	case len(uses) == 0:
		return Message{}, &Error{Kind: InvalidRequest, Err: invalidError("the message holds no tool use")}
	}
	if err := ctx.Err(); err != nil {
		return Message{}, err
	}

	type answer struct {
		index  int
		result ToolResult
	}
	// The buffer holds every answer, so a goroutine finishing after Execute returned never blocks.
	answers := make(chan answer, len(uses))
	for i, u := range uses {
		go func() {
			res := ToolResult{ToolUseID: u.ID, Content: []Content{Text{Text: "the tool panicked"}}, IsError: true}
			defer func() {
				_ = recover()
				answers <- answer{index: i, result: res}
			}()
			res = s.call(ctx, u)
		}()
	}

	results := make([]Content, len(uses))
	for range uses {
		select {
		case a := <-answers:
			results[a.index] = a.result
		case <-ctx.Done():
			return Message{}, ctx.Err()
		}
	}
	return Message{Role: RoleUser, Content: results}, nil
}

// call runs the tool u names and returns its answer to u.
func (s ToolSet) call(ctx context.Context, u ToolUse) ToolResult {
	t, ok := s.lookup(u.Name)
	if !ok || t.run == nil {
		return ToolResult{ToolUseID: u.ID, Content: []Content{Text{Text: "unknown tool"}}, IsError: true}
	}
	content, isError := t.run(ctx, u.Input)
	return ToolResult{ToolUseID: u.ID, Content: content, IsError: isError}
}
