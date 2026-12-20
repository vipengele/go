package conversational_test

import (
	"context"
	"fmt"
	"log"
	"testing"

	"go.vipengele.org/ai/conversational/core"
	"go.vipengele.org/ai/conversational/core/conversationaltest"
)

// Example runs a conversation in which the model calls a tool twice: the caller streams, runs the tools the
// assistant message asks for, appends both messages and streams again. The first call's input does not
// decode, and the failure is returned to the model as a result with IsError set, like any other result.
// Content of earlier turns is marked cacheable as the conversation grows, since the Accumulator and Execute
// produce unmarked content.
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
	tb := &exampleTB{}
	model := conversationaltest.New(tb,
		conversationaltest.ToolUseReply("call-1", "weather", `{"city":1}`),
		conversationaltest.ToolUseReply("call-2", "weather", `{"city":"Porto"}`),
		conversationaltest.TextReply("The first lookup failed; it is sunny in Porto."),
	)

	ctx := context.Background()
	req := conversational.Request{
		System: conversational.Prompt{{Text: "You report the weather.", Cache: true}},
		Tools:  tools,
		Messages: []conversational.Message{
			{Role: conversational.RoleUser, Content: []conversational.Content{
				conversational.Text{Text: "What is the weather in Lisbon?"},
				conversational.Image{MediaType: "image/png", Data: []byte{0}},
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
			r, ok := c.(conversational.ToolResult)
			if !ok || r.IsError {
				continue
			}
			fmt.Println(r.Content[0].(conversational.Text).Text)
		}
		req.Messages = append(markCached(req.Messages), resp.Message, results)
		if err := req.Validate(); err != nil {
			log.Fatal(err)
		}
	}

	// Every request carries the content of the earlier turns marked cacheable and the newest turn
	// unmarked. The second request's last message answers the failed call, and the third's answers the
	// second.
	reqs := model.Requests()
	if len(reqs) != 3 {
		log.Fatalf("got %d requests, want 3", len(reqs))
	}
	for i, r := range reqs {
		fmt.Printf("request %d\n", i+1)
		for _, m := range r.Messages {
			var cached []bool
			for _, c := range m.Content {
				switch c := c.(type) {
				case conversational.Text:
					cached = append(cached, c.Cache)
				case conversational.ToolUse:
					cached = append(cached, c.Cache)
				case conversational.ToolResult:
					cached = append(cached, c.Cache)
				case conversational.Image:
					cached = append(cached, c.Cache)
				}
			}
			fmt.Printf("%s cached=%v\n", m.Role, cached)
		}
	}
	for _, w := range []struct {
		req  int
		want string
	}{{1, "call-1"}, {2, "call-2"}} {
		i, want := w.req, w.want
		msgs := reqs[i].Messages
		found := false
		for _, c := range msgs[len(msgs)-1].Content {
			if r, ok := c.(conversational.ToolResult); ok && r.ToolUseID == want {
				status := "ok"
				if r.IsError {
					status = "error"
				}
				fmt.Printf("request %d carries %s: %s\n", i+1, want, status)
				found = true
			}
		}
		if !found {
			log.Fatalf("request %d carries no result for %s", i+1, want)
		}
	}

	for i := len(tb.cleanups) - 1; i >= 0; i-- {
		tb.cleanups[i]()
	}
	// Output:
	// sunny in Porto
	// The first lookup failed; it is sunny in Porto.
	// request 1
	// user cached=[false false]
	// request 2
	// user cached=[true true]
	// assistant cached=[false]
	// user cached=[false]
	// request 3
	// user cached=[true true]
	// assistant cached=[true]
	// user cached=[true]
	// assistant cached=[false]
	// user cached=[false]
	// request 2 carries call-1: error
	// request 3 carries call-2: ok
}

// exampleTB is the testing.TB of an example: a failure ends the example, and the cleanups it records run
// when the example calls them, newest first, as a test runs them when it ends.
type exampleTB struct {
	testing.TB
	cleanups []func()
}

func (*exampleTB) Helper()                   {}
func (b *exampleTB) Cleanup(f func())        { b.cleanups = append(b.cleanups, f) }
func (*exampleTB) Errorf(f string, a ...any) { log.Fatalf(f, a...) }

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
			case conversational.Image:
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
