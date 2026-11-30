# resilience

`go.vipengele.org/resilience`: resilience policies that wrap a call (timeout, retry, circuit
breaker, rate limiter, bulkhead) and share one contract, so they compose in any order. Time comes
from the commons clock. Read `doc.go` first. Its only sibling dependency is `go.vipengele.org/commons`.

## Commands (run from `source/resilience`)

```bash
go build ./...
go vet ./...
go test -race -shuffle=on ./...
gofmt -l .
golangci-lint run
go mod tidy
```

## Gotchas

- `depguard` in `.golangci.yml` allows the standard library, `go.vipengele.org/commons` and this
  module, nothing else. Every dependent inherits what is added here.
- `commons` is required with a directory `replace` while the two are developed together
  (`agentic/rules/a-sibling-is-developed-by-a-directory-replace.md`).
