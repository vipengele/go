// Package anthropic is the Anthropic adapter of [go.vipengele.org/ai/conversational/core]: it implements
// conversational.Model over the Anthropic Messages API.
//
// A model is built from options, or from a settings string of the same options:
//
//	model, err := anthropic.NewBuilder(client, apiKey).
//		WithModel("claude-haiku-5-5").
//		WithMaxTokens(1024).
//		WithCacheTTL(time.Hour).
//		Build()
//
//	model, err := anthropic.New(client, apiKey, "model=claude-haiku-5-5;max_tokens=1024;cache_ttl=1h")
//
// The API key is never part of the settings. Thinking has four states: unset, the default, sends no
// thinking field and leaves the choice to the provider's default for the model; WithThinking(0), or
// thinking=0, sends it disabled; WithThinking with a budget of at least 1024 tokens, or thinking=<budget>,
// sends it enabled with that budget; WithAdaptiveThinking, or thinking=adaptive, sends adaptive thinking. A
// budget and adaptive thinking each refuse a temperature.
//
// The model streams a request as conversational events;
// conversational.Complete folds them into a response. A conversation with tools is a loop: complete, run
// the tools the assistant message asks for with ToolSet.Execute, append both messages and complete again.
// The caller marks the content of earlier turns cacheable, and the adapter puts at most three cache
// breakpoints on the last marked block of the tools, the system prompt and the messages. The provider
// caches in that order, so a breakpoint covers every section before it: a tool marked Uncached leaves the
// system prompt and the messages without one, and a system block that is neither marked nor blank leaves
// the messages without one. Content that varies between requests therefore belongs in the last user
// message, not in an unmarked system block, when the conversation is to be cached.
//
// Requests go through the given httpclient.Client and nothing else: the adapter reads no ANTHROPIC_*
// environment variable. It marks each request idempotent, so the client's retry filter may repeat it, and it
// sends none itself. A repeat makes 429 and 529 safe to retry, and it can also follow an ambiguous transport
// failure, where the request reached the provider and the response was lost, so the call can be billed twice;
// the application's retry policy decides which outcomes repeat. Each request carries an httpclient.Attributes of its own: the client's filters do not
// see the attributes the caller's context carries, and the caller cannot read back from its own set what
// they record, such as httpclient.Attempts or the circuit state.
//
// A failed call is an *ai.Error, of package [go.vipengele.org/ai/core], whose Err is the SDK's *sdk.Error,
// for errors.As, without the request: the request headers, with the API key, and the body, with the
// prompt, are cleared. The cause's Error text can carry the provider's message, so a caller does not log it or return it to an end user.
//
// The httpclient.Client given to the adapter must have no timeout or bulkhead filter that holds its
// deadline until the response body closes, since it would cut a stream mid-response.
package anthropic
