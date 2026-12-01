---
about: "resilience.NewTimeout decides a timeout by context.Cause(opCtx) being its own *RefusalError, never by ctx.Err(), because on a non-system clock the op context ends with context.Canceled while the system clock's ends with context.DeadlineExceeded"
saw:
  - source/resilience/timeout.go
  - source/resilience/errors.go
  - source/commons/clock/clocktest/manual.go
---

- `timeout.Do` (`source/resilience/timeout.go`) builds the op context two ways: `context.WithTimeoutCause` when `clock.IsSystem`, and `context.WithCancelCause` plus `clk.AfterFunc` for any other clock. `WithCancelCause` cannot report `context.DeadlineExceeded`, so after a timeout `opCtx.Err()` is `DeadlineExceeded` on the system clock and `Canceled` on a manual clock. `context.Cause(opCtx)` is the refusal on both.
- Do therefore compares `context.Cause(opCtx)` to the per-call `*RefusalError` by identity. A caller's context that ends first passes on its own cause, which is never that refusal, so a caller cancel is never reported as a timeout. Code that tests `opCtx.Err()` to detect the policy's timeout breaks on the manual clock.
- `RefusalError.Is` (`source/resilience/errors.go`) matches `context.DeadlineExceeded` only for `ReasonTimeout`, which is how a timeout refusal still satisfies `errors.Is(err, context.DeadlineExceeded)`.
- `clocktest.Manual.AfterFunc` runs the callback synchronously inside `Advance` (`source/commons/clock/clocktest/manual.go`), so a test sees the cancelled op context as soon as `Advance` returns.
