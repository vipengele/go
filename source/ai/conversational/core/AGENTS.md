# conversational

`go.vipengele.org/ai/conversational/core`: the provider-neutral core of conversational model access: the
conversation types, validation, streaming events and the accumulator, typed tools and their concurrent
execution, and the settings string. A provider adapter implements `Model` in a package of its own. Read
`doc.go` first. It requires `go.vipengele.org/jsonschema` for tool schemas and nothing else.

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

- `depguard` in `.golangci.yml` allows the standard library, `go.vipengele.org/jsonschema` and this
  module (its subpackage `conversationaltest` included), nothing else.
- `gochecknoglobals` rejects any package-level `var`, test files included: tables and fixtures are
  functions or constants.
- Content types are used by value. `Validate` rejects a `*Text`, a `*ToolUse` or a nil in a `Content`
  slice as `InvalidRequest`, and the accumulator and adapters handle only the value types.
- `StopReason` constants carry a `Stop` prefix (`StopToolUse`) because `ToolUse` is a content type.
- The cacheable rule is a leading run, and `Reasoning` never breaks it; content nested in a
  `ToolResult` is never marked. The accumulator and `Execute` produce unmarked content, so the caller
  marks earlier turns (`example_test.go`).
- `Error.Error()` never prints the cause, except the text of an `invalidError`, a cause this package
  makes. Build one from positions, event and tool names and settings keys (a settings error can quote the
  settings string), never from message content, and never wrap an adapter's or an SDK's error in one:
  such a cause may quote the prompt.
- `Execute` runs the handlers on at most `maxConcurrentTools` (16) workers, which take the tool uses in
  message order, though handlers may begin and run in any order and results follow message order; none is dropped for batch size, and one no worker has taken when the context is done never starts.
- `Execute` returns on cancellation without waiting for handlers that ignore their context.
- Settings carry no secret and an adapter never reads an API key from them. An error from `ParseSettings` or
  `Unused` can quote any text the grammar reads as a key, including a fragment of a value after a `;`.
- `conversationaltest.New` takes a `testing.TB`, fails it when `Stream` is called beyond the scripts and
  when a script is left unused at cleanup; an example, which has no `testing.TB`, supplies a stub.
- The JSON encoding (`codec.go`) is versioned: `EncodeMessage` and `EncodeResponse` write `"v":1`, and a
  decode of any other version returns `UnsupportedVersionError`. A change to the wire shape that old
  readers cannot read bumps `codecVersion`. Strings are JSON strings, so invalid UTF-8 becomes U+FFFD.
- `PromptDigest` and `ToolSetDigest` length-prefix every field and ignore cache marks; a new field that
  changes what a provider sees belongs in the digest.
- `ModelDescription.Settings` is sorted `key=value` pairs joined by `;` and carries no credential or
  transport detail, since a record embeds it as it is.
