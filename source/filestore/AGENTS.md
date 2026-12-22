# filestore

`go.vipengele.org/filestore`: named files that a service reads from a store and keeps current while
it runs: the `Store` seam, the polling `Cache` with per-file hooks, and an on-disk copy as the
fallback when the store is unreachable. `memstore` is the in-memory store and `storetest` the
conformance suite every store passes. Read `doc.go` first. Its only sibling dependency is `go.vipengele.org/commons`.

## Commands (run from `source/filestore`)

```bash
go build ./...
go vet ./...
go test -race -shuffle=on ./...
gofmt -l .
golangci-lint run
go mod tidy
```

## Gotchas

- `s3/` is a nested project, the S3-compatible `Store` (`s3/AGENTS.md`): a module of its own that
  the commands above do not cover.
- `depguard` in `.golangci.yml` allows the standard library, `go.vipengele.org/commons` and this
  module, nothing else. Every dependent inherits what is added here.
- `commons` is required at its last tag and developed through the root `go.work`
  (`.agentic-toolkit/definitions/rules/a-sibling-is-required-at-a-tag-and-developed-through-go-work.md`).
- A missing file keeps its last good copy only when it is registered by name. A file under a
  prefix that a successful listing omits is revoked: `Get` stops serving it and its disk copy is
  deleted, and a listing that comes back empty revokes everything under the prefix (ADR-0061).
- The test kit package `storetest` is exempt from `forbidigo`, since a kit may start its own
  context.
