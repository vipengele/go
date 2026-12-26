# anthropic

`go.vipengele.org/ai/anthropic`: the Anthropic adapter of `go.vipengele.org/ai/conversational/core`. It
implements `conversational.Model` over the Messages API, streaming, through the official SDK, which sends
through a caller-supplied `httpclient.Client`. Content, messages, usage, settings, the model description and
the error are those of `go.vipengele.org/ai/core`, package `ai` (ADR-0062). Read `doc.go` first. The package is named `anthropic`; the
SDK is imported as `sdk`.

## Commands (run from `source/ai/anthropic`)

```bash
go build ./...
go vet ./...
go test -race -shuffle=on ./...
gofmt -l .
golangci-lint run
go mod tidy
ANTHROPIC_TEST_API_KEY=... go test -run Live -v ./...   # the live test, by hand
```

## Gotchas

- `depguard` in `.golangci.yml` allows the standard library, this module,
  `go.vipengele.org/ai/conversational/core`, `go.vipengele.org/ai/core`, `go.vipengele.org/httpclient` and the
  Anthropic SDK, nothing else.
- `gochecknoglobals` rejects any package-level `var`, test files included: tables and fixtures are
  functions or constants.
- The SDK client is built with `WithoutEnvironmentDefaults` and `WithMaxRetries(0)`: no `ANTHROPIC_*`
  variable reaches a request, and retries belong to the `httpclient.Client`. The doer marks every request
  `Idempotent`, so the client's retry filter may repeat a POST: 429 and 529 retry safely, and a repeat after an
  ambiguous transport failure (the request reached the provider, the response was lost) can bill the call
  twice. The application's retry policy decides which outcomes repeat. The body of a response with status 400
  or above is capped at `maxErrorBody`, since the SDK reads it to its end; any other body fails once
  `maxEventBytes` arrive without a blank line, since the SDK buffers one event whole. The mark goes into a fresh
  `httpclient.Attributes` per request, with the caller's set hidden: `httpclient.WithAttributes` reuses a
  set the context already carries, and marking that one would make the caller's later POSTs retryable. The
  filters therefore neither see the caller's attributes nor write theirs back: the caller cannot read
  `httpclient.Attempts` or the circuit state from its own set.
- The `httpclient.Client` given to the adapter must have no timeout or bulkhead filter that holds its
  deadline until the response body closes: it cuts a stream mid-response.
- At most three cache breakpoints, one each in the tools, the system prompt and the messages, each on the
  last block marked cacheable. A `Reasoning` carries no mark and never gets a breakpoint.
- A `Reasoning` is a thinking block whose signature is its `Opaque`, sent back byte for byte. A redacted
  thinking block is a `Reasoning` whose `Opaque` starts with `redactedPrefix` followed by the block's data.
- Thinking is `settings.thinking`, a `thinkingMode`, with the budget in `settings.budget`. Unset sends no
  `thinking` field, so the provider's default for the model applies; `WithThinking(0)` sends
  `{"type":"disabled"}`, a budget sends `enabled` with `budget_tokens`, and `WithAdaptiveThinking` sends
  `{"type":"adaptive"}`. A model that thinks only adaptively refuses a budget, and nothing checks that
  offline. A budget and adaptive thinking each refuse a temperature.
- The cause of a classified error is a copy of the SDK's `*sdk.Error` whose request keeps only its method and
  URL and whose response has no body and no request. Its `Error()` text can carry the provider's message, so
  it is documented as unfit to log or show to an end user.
- Errors name a position or a setting and never a value, the API key or the prompt. Only a settings string's
  errors, which `ai.ParseSettings` and `Unused` make, print their cause; the adapter marks none of its own with
  `ai.Printable`, so a position is read from `Err`.
- The `testdata/*.sse` fixtures are written by hand from the API's documented events, so they prove the
  mapping and not that the API still behaves so; `live_test.go` is that check. It is skipped without
  `ANTHROPIC_TEST_API_KEY` and has no CI job. Run it by hand after a change to the request mapping, the
  stream mapping or the error mapping, and attach its output to the pull request.
- `Describe` builds the `ai.ModelDescription` from the settings alone, with effective values for `cache_ttl`
  and `max_tokens`; a new setting that changes what the provider is asked must appear in it, or two
  differently configured models describe as one.
