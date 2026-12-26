# ai

`go.vipengele.org/ai/core`, package `ai`: the types every AI seam shares, which are content, the prompt,
messages and their JSON encoding, token usage, model settings, a model's description of itself and the error (ADR-0062). Read
`doc.go` first. It requires the standard library only.

## Commands (run from `source/ai/core`)

```bash
go build ./...
go vet ./...
go test -race -shuffle=on ./...
gofmt -l .
golangci-lint run
go mod tidy
```

## Gotchas

- `depguard` in `.golangci.yml` allows the standard library and `go.vipengele.org/ai/core`, nothing else.
- `gochecknoglobals` rejects any package-level `var`, test files included: tables and fixtures are
  functions or constants.
- Content types are used by value. A `*Text` satisfies `Content` but is not one of the content types, and
  calling its methods through a nil pointer panics, so switch on the value types, as `IsCacheable` does.
- `Error.Error()` never prints the cause, except the text of one marked by `Printable`. Build a marked cause
  from positions and settings keys (a settings error can quote the settings string), never from prompt or
  response content, and never mark an adapter's or an SDK's error or one that wraps it: such a cause may
  quote the prompt.
- The JSON encoding of a `Message` (`codec.go`) is versioned: `EncodeMessage` writes `"v":1`, and a decode
  of any other version returns `UnsupportedVersionError`. A change to the wire shape that old readers cannot
  read bumps `codecVersion`; `EncodeMessageBody` carries no version, so whatever embeds it bumps its own.
  Strings are JSON strings, so invalid UTF-8 becomes U+FFFD.
- Settings carry no secret and an adapter never reads an API key from them. An error from `ParseSettings` or
  `Unused` can quote any text the grammar reads as a key, including a fragment of a value after a `;`.
- `ModelDescription.Settings` is sorted `key=value` pairs joined by `;` and carries no credential or
  transport detail, since a record embeds it as it is.
