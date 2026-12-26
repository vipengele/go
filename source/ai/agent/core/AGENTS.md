# agent

`go.vipengele.org/ai/agent/core`: the core of an agent built on `go.vipengele.org/ai/conversational/core`
and the messages of `go.vipengele.org/ai/core` (package `ai`),
with the `Store` that keeps its conversation between turns. Read `doc.go` first. It requires only
the standard library.

## Commands (run from `source/ai/agent/core`)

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
  `go.vipengele.org/ai/conversational/core` and this module, nothing else.
- `gochecknoglobals` rejects any package-level `var`, test files included: tables and fixtures are
  functions or constants.
