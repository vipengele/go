package conversational_test

import (
	"context"
	"fmt"
	"log"
	"testing"

	"go.vipengele.org/llm/conversational"
	"go.vipengele.org/llm/conversational/conversationaltest"
)

// Example runs a conversation in which the model calls a tool: the caller streams, runs the tools the
// assistant message asks for, appends both messages and streams again. Content of earlier turns is marked
// cacheable as the conversation grows, since the Accumulator and Execute produce unmarked content.
func Example() {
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
		log.Fatal(err)
	}
	tools, err := conversational.NewToolSet(weather)
	if err != nil {
		log.Fatal(err)
	}

	// The scripted model stands in for a provider adapter. An example has no *testing.T, so exampleTB
	// supplies the testing.TB the model needs; in a test, pass t.
	model := conversationaltest.New(exampleTB{},
		conversationaltest.ToolUseReply("call-1", "weather", `{"city":"Lisbon"}`),
		conversationaltest.TextReply("It is sunny in Lisbon."),
	)

	ctx := context.Background()
	req := conversational.Request{
		System: conversational.Prompt{{Text: "You report the weather.", Cache: true}},
		Tools:  tools,
		Messages: []conversational.Message{
			{Role: conversational.RoleUser, Content: []conversational.Content{
				conversational.Text{Text: "What is the weather in Lisbon?"},
			}},
		},
	}

	for {
		resp, err := conversational.Complete(ctx, model, req)
		if err != nil {
			log.Fatal(err)
		}
		if resp.Stop != conversational.StopToolUse {
			fmt.Println(resp.Message.Content[0].(conversational.Text).Text)
			break
		}
		results, err := tools.Execute(ctx, resp.Message)
		if err != nil {
			log.Fatal(err)
		}
		for _, c := range results.Content {
			if r, ok := c.(conversational.ToolResult); ok && r.IsError {
				log.Fatalf("tool %s failed: %v", r.ToolUseID, r.Content)
			}
		}
		req.Messages = append(markCached(req.Messages), resp.Message, results)
		if err := req.Validate(); err != nil {
			log.Fatal(err)
		}
	}
	// Output: It is sunny in Lisbon.
}

// exampleTB is the testing.TB of an example: a failure ends the example, and there is no cleanup to run.
type exampleTB struct{ testing.TB }

func (exampleTB) Helper()                   {}
func (exampleTB) Cleanup(func())            {}
func (exampleTB) Errorf(f string, a ...any) { log.Fatalf(f, a...) }

// markCached returns msgs with every block marked cacheable, so the next request caches the whole
// conversation so far and its new turn follows the marked prefix.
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
