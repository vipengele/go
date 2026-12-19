package anthropic_test

import (
	"context"
	"fmt"
	"log"
	"os"
	"time"

	"go.vipengele.org/ai/anthropic"
	"go.vipengele.org/ai/conversational"
	"go.vipengele.org/httpclient"
)

// Example builds a model from its options, or from the same options as a settings string, and streams one
// turn. The example has no Output since it needs the network and an API key.
func Example() {
	client, err := httpclient.New()
	if err != nil {
		log.Fatal(err)
	}
	key := os.Getenv("ANTHROPIC_API_KEY")

	model, err := anthropic.NewBuilder(client, key).
		WithModel("claude-haiku-5-5").
		WithMaxTokens(1024).
		WithCacheTTL(time.Hour).
		Build()
	if err != nil {
		log.Fatal(err)
	}
	// The same model from a settings string.
	same, err := anthropic.New(client, key, "model=claude-haiku-5-5;max_tokens=1024;cache_ttl=1h")
	if err != nil {
		log.Fatal(err)
	}
	_ = same

	req := conversational.Request{
		System: conversational.Prompt{{Text: "You are terse.", Cache: true}},
		Messages: []conversational.Message{{
			Role:    conversational.RoleUser,
			Content: []conversational.Content{conversational.Text{Text: "Say hello."}},
		}},
	}
	// The loop that runs tools between turns is the one of go.vipengele.org/ai/conversational's example.
	resp, err := conversational.Complete(context.Background(), model, req)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(resp.Message.Content[len(resp.Message.Content)-1].(conversational.Text).Text)
}
