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
- `commons` is required at its last tag and developed through the root `go.work`
  (`.agentic-toolkit/definitions/rules/a-sibling-is-required-at-a-tag-and-developed-through-go-work.md`).
- `NewTimeout`'s `Policy` is also a `Deadliner`: `Do` and `Deadline` share `start`, so their
  events are identical. `Do` defers `release` rather than calling `done`, so a panic in the
  operation ends its context and emits no `EventAttemptFinished`.
- `NewRetry` never retries a success or a `*RefusalError` whose reason is not `ReasonTimeout`; the
  predicate, the delay hook and the call overrides (`WithRetryPredicate`, `WithRetryDelay`, an
  unexported context key, ADR-0045) only run for a failed attempt that is retryable. To tell a
  timeout from a cancel use the `*RefusalError`, never `ctx.Err()`: under `clocktest.Manual` a
  timeout cancels with `Canceled`.
- Tests of a wait use `clocktest.Manual`: wait for `Pending()` before `Advance`, and never sleep.
  A `Listener` may run from several goroutines, so a test's recorder takes a lock.
- `NewCircuitBreaker` returns the concrete `*CircuitBreaker`, not a `Policy`, for `State`,
  `Snapshot`, `Reset` and `ForceOpen`. Open to half-open is evaluated lazily from the clock inside
  `Do`, `State` and `Snapshot`, so those emit `EventCircuitState` and `Pending()` stays 0. One
  mutex guards the state and listeners run after it is released; outcomes of an earlier
  generation (bumped on open, close, reset, force) are discarded. A call override
  (`WithFailurePredicate`) never sees a success or a caller's ended context. A refusal other than a
  timeout that the predicate rejects is ignored, not a success.
- `NewRateLimiter` returns the concrete `*RateLimiter` for `Acquire` and `TryAcquire`. The bucket
  (`ratelimit_bucket.go`) is a time debt (`theoretical`, a GCRA), not a counter: no timer, no
  goroutine, and every duration saturates. A call that waits reserves first, so later callers queue
  behind it; a cancelled wait releases its permits, and callers already queued keep their waits.
  A refusal takes nothing. `n` above the capacity is refused with a `RetryAfter` of zero.
- `NewBulkhead` returns the concrete `*Bulkhead` for `Available` and `Acquire`, whose `release`
  is the same unexported `release` as `Do`'s, behind a `sync.Once`. One mutex guards the places and
  the FIFO queue; a place released with a waiter queued is handed to it without freeing it. Each
  waiter owns one `AfterFunc` on the clock (so `Pending()` is the queue length), and its signal
  channel is buffered and written only by whoever removes the waiter from the queue, under the
  lock. Listeners run after the lock is released. A queued caller whose context ends leaves the
  queue; a place granted in the same instant is given back.
- `Compose` runs members first-outermost and is named `a>b>c`; one member is returned as is.
  `PolicySet` (`policyset.go`) layers built-in defaults (`builtinDefaults()`, a function, never a
  package variable), kind modifiers, name modifiers and the creation override (`config.go`). A
  modifier is type-erased to `func(any)` and the kind comes from `kindOf[C]()`. `Get[C]` is a
  package function (methods cannot be generic): it creates once per (kind, name) under a mutex and
  names the policy `<name>/<kind>`; an override for an existing one is a `*ConfigError` with Option
  `override`. `Pipeline` members are the kinds with name configuration (a nil modifier counts) or
  already created, never the kind defaults alone. `NewPolicySet` builds and discards every
  resolution it can know, so `Get` and `Pipeline` of configured names cannot fail on validation.
- `SlogListener` (`slog.go`) is the only logging in the package: a `Listener` that keeps no state and
  takes no lock. It takes a `*logging.Logger` (commons), and a nil one resolves to `logging.Default()` once, when the listener is built,
  which writes through `slog.Default()`. Levels are fixed by kind, an unnamed kind is Info, and
  `EventTimeout` is Debug because the same timeout also arrives as `EventRefused` at Warn. A test that swaps `slog.Default` must not run in parallel.
