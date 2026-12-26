# conversational

`go.vipengele.org/ai/conversational/core`: the provider-neutral core of conversational model access: the
request and response, validation, streaming events and the accumulator, typed tools and their concurrent
execution. A provider adapter implements `Model` in a package of its own. Read `doc.go` first. It requires
`go.vipengele.org/ai/core` (package `ai`) and `go.vipengele.org/jsonschema` for tool schemas. What every AI
seam shares lives in `ai/core` and is imported from there, with no alias here (ADR-0062): content, the prompt,
messages and their JSON encoding, token usage, model settings, a model's description of itself and the error.

## Commands (run from `source/ai/conversational/core`)

```bash
go build ./...
go vet ./...
go test -race -shuffle=on ./...
gofmt -l .
golangci-lint run
go mod tidy
```

## Gotchas

- `depguard` in `.golangci.yml` allows the standard library, `go.vipengele.org/ai/core`,
  `go.vipengele.org/jsonschema` and this module (its subpackage `conversationaltest` included), nothing else.
- `gochecknoglobals` rejects any package-level `var`, test files included: tables and fixtures are
  functions or constants.
- `Validate` rejects a `*ai.Text`, a `*ai.ToolUse` or a nil in a `Content` slice as `InvalidRequest`, and the
  accumulator handles only the value types.
- `StopReason` constants carry a `Stop` prefix (`StopToolUse`) because `ai.ToolUse` is a content type.
- The cacheable rule is a leading run, and `Reasoning` never breaks it; content nested in a
  `ToolResult` is never marked. The accumulator and `Execute` produce unmarked content, so the caller
  marks earlier turns (`example_test.go`).
- The errors this package makes print their cause, through `ai.Printable`. Build one from positions, event
  and tool names, never from message content, and never wrap an adapter's or an SDK's error in one: such a
  cause may quote the prompt.
- `Execute` runs the handlers on at most `maxConcurrentTools` (16) workers, which take the tool uses in
  message order, though handlers may begin and run in any order and results follow message order; none is dropped for batch size, and one no worker has taken when the context is done never starts.
- `Execute` returns on cancellation without waiting for handlers that ignore their context.
- `conversationaltest.New` takes a `testing.TB`, fails it when `Stream` is called beyond the scripts and
  when a script is left unused at cleanup; an example, which has no `testing.TB`, supplies a stub.
- The stored form of a `Response` (`codec.go`) is versioned on its own: `EncodeResponse` writes `"v":1`
  around the body `ai.EncodeMessageBody` makes, and a decode of any other version returns
  `ai.UnsupportedVersionError`. A change to the wire shape that old readers cannot read, in the envelope or
  in the message body, bumps `codecVersion`. The envelope is encoded with `SetEscapeHTML(false)`, or the
  body's `<`, `>` and `&` are rewritten.
- `PromptDigest` and `ToolSetDigest` length-prefix every field and ignore cache marks; a new field that
  changes what a provider sees belongs in the digest.
