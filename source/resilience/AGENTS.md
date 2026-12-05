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
- `NewRetry` never retries a success or a `*RefusalError` whose reason is not `ReasonTimeout`; the
  predicate, the delay hook and the call overrides (`WithRetryPredicate`, `WithRetryDelay`, an
  unexported context key, ADR-0045) only run for a failed attempt that is retryable. To tell a
  timeout from a cancel use the `*RefusalError`, never `ctx.Err()`: under `clocktest.Manual` a
  timeout cancels with `Canceled`.
- Tests of a wait use `clocktest.Manual`: wait for `Pending()` before `Advance`, and never sleep.
  A `Listener` may run from several goroutines, so a test's recorder takes a lock.
