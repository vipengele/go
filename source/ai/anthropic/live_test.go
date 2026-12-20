package anthropic

import (
	"context"
	"os"
	"strings"
	"testing"

	"go.vipengele.org/ai/conversational/core"
	"go.vipengele.org/httpclient"
)

// longPrefix returns a system text well past the minimum cacheable length of the live model.
func longPrefix() string {
	const sentences = "The harbour opens at dawn and the boats leave one by one. " +
		"Each captain checks the weather, the tide and the nets before the first line is cast. " +
		"By noon the market fills with fish, and the buyers argue over the price of every crate. "
	return strings.Repeat(sentences, 120)
}

// TestLiveCacheRead calls the real API twice with the same cacheable prefix and expects the second call to
// read it from the cache. It runs only when ANTHROPIC_TEST_API_KEY is set.
func TestLiveCacheRead(t *testing.T) {
	key := os.Getenv("ANTHROPIC_TEST_API_KEY")
	if key == "" {
		t.Skip("ANTHROPIC_TEST_API_KEY is not set")
	}
	client, err := httpclient.New()
	if err != nil {
		t.Fatal(err)
	}
	model, err := New(client, key, "model=claude-haiku-5-5;max_tokens=16")
	if err != nil {
		t.Fatal(err)
	}
	req := conversational.Request{
		System:   conversational.Prompt{{Text: longPrefix(), Cache: true}},
		Messages: []conversational.Message{userText("Reply with one word.")},
	}
	var usage conversational.Usage
	for i := range 2 {
		resp, err := conversational.Complete(context.Background(), model, req)
		if err != nil {
			t.Fatalf("call %d: %v", i+1, err)
		}
		usage = resp.Usage
		t.Logf("call %d usage: %+v", i+1, usage)
	}
	if usage.CacheRead <= 0 {
		t.Errorf("second call CacheRead = %d, want > 0", usage.CacheRead)
	}
}
