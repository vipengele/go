package conversational

import (
	"context"
	"errors"
	"fmt"

	"go.vipengele.org/ai/core"
)

// maxConcurrentTools is how many workers, and so handlers, one Execute runs at once.
const maxConcurrentTools = 16

// Execute runs the ToolUses of the assistant message concurrently and returns the user message that answers
// them: one ToolResult per ToolUse, in the order of the tool uses. At most 16 workers run the handlers, so a
// model asking for hundreds of tool calls never has more than 16 running together. Workers take the tool uses
// in message order as they free, but handlers may begin and run in any order; the results follow message
// order, and none is dropped for the size of the batch.
//
// A tool that fails reaches the model, not the caller: an unknown tool name, input that does not decode, a
// handler error (the result holds the error's text) and a handler panic (the result says only that the tool
// panicked) each become a ToolResult with IsError set.
//
// When ctx is done before every tool has answered, Execute returns ctx.Err() at once, with no message, and
// a tool use no worker has taken yet never starts. The handlers receive ctx; one that ignores it keeps
// running after Execute returns, and stopping it is the handler's affair. Its result is discarded, and its
// worker ends when the handler does.
//
// A message that is not from the assistant, holds no ToolUse or holds two ToolUse blocks with one ID is an
// *ai.Error of kind ai.InvalidRequest; no handler runs, and the error names the content positions, not the ID.
func (s ToolSet) Execute(ctx context.Context, assistant ai.Message) (ai.Message, error) {
	var uses []ai.ToolUse
	ids := map[string]int{}
	for j, c := range assistant.Content {
		if u, ok := c.(ai.ToolUse); ok {
			if first, dup := ids[u.ID]; dup {
				return ai.Message{}, invalidRequest(
					fmt.Sprintf("content %d: a tool use repeats the ID of content %d", j, first))
			}
			ids[u.ID] = j
			uses = append(uses, u)
		}
	}
	switch {
	case assistant.Role != ai.RoleAssistant:
		return ai.Message{}, invalidRequest("tools run from an assistant message only")
	case len(uses) == 0:
		return ai.Message{}, invalidRequest("the message holds no tool use")
	}
	if err := ctx.Err(); err != nil {
		return ai.Message{}, err
	}

	type job struct {
		index int
		use   ai.ToolUse
	}
	type answer struct {
		index  int
		result ai.ToolResult
	}
	// The workers share only the queue, never the slice of uses: a receive clears the slot it reads, and
	// Execute drains the rest when ctx is done, so a handler still running after Execute returned keeps its
	// own input reachable and no other.
	queue := make(chan job, len(uses))
	for i, u := range uses {
		queue <- job{index: i, use: u}
	}
	close(queue)
	// The channel holds no answer: Execute receives each one while ctx is live, and a worker finishing once
	// ctx is done drops its result, so it neither blocks nor leaves the result reachable from a worker still
	// running.
	answers := make(chan answer)
	run := func(j job) {
		res := ai.ToolResult{ToolUseID: j.use.ID, Content: []ai.Content{ai.Text{Text: "the tool panicked"}}, IsError: true}
		defer func() {
			_ = recover()
			select {
			case answers <- answer{index: j.index, result: res}:
			case <-ctx.Done():
			}
		}()
		res = s.call(ctx, j.use)
	}
	var work func()
	work = func() {
		finished := false
		// A handler calling runtime.Goexit ends its worker; another takes its place so no use is lost.
		defer func() {
			if !finished {
				go work()
			}
		}()
		for j := range queue {
			// A use not taken once ctx is done never starts, and sends no answer, so Execute ends on ctx.Done.
			if ctx.Err() != nil {
				break
			}
			run(j)
		}
		finished = true
	}
	for range min(maxConcurrentTools, len(uses)) {
		go work()
	}

	// An answer and the cancellation can be ready together, and select picks either; the check after each
	// receive keeps an answer that wins that race from completing the message once ctx is done.
	results := make([]ai.Content, len(uses))
	for range uses {
		select {
		case a := <-answers:
			results[a.index] = a.result
			if ctx.Err() == nil {
				continue
			}
		case <-ctx.Done():
		}
		for range queue {
		}
		return ai.Message{}, ctx.Err()
	}
	return ai.Message{Role: ai.RoleUser, Content: results}, nil
}

// invalidRequest is the *ai.Error of a message Execute refuses. Its text is printed, so msg carries no
// message content.
func invalidRequest(msg string) error {
	return &ai.Error{Kind: ai.InvalidRequest, Err: ai.Printable(errors.New(msg))}
}

// call runs the tool u names and returns its answer to u.
func (s ToolSet) call(ctx context.Context, u ai.ToolUse) ai.ToolResult {
	t, ok := s.lookup(u.Name)
	if !ok || t.run == nil {
		return ai.ToolResult{ToolUseID: u.ID, Content: []ai.Content{ai.Text{Text: "unknown tool"}}, IsError: true}
	}
	content, isError := t.run(ctx, u.Input)
	return ai.ToolResult{ToolUseID: u.ID, Content: content, IsError: isError}
}
