---
about: "host and cli/core take an error as a stop or an interruption only when every leaf of it is one, so a label joined to a cancellation with a second %w is written and exits 1"
saw:
  - source/host/errors.go
  - source/cli/core/execute.go
  - source/postgres/tx.go
  - source/daemon/daemoncmd/update.go
---

`isOnly` (source/host/errors.go) and `isCancellation` (source/cli/core/execute.go) walk joined errors to
their leaves. `fmt.Errorf("%w: %w", ErrLabel, ctx.Err())` therefore fails a command after an interrupt,
where one `%w` ends it with 130 and nothing written.

A call site a cancelled context reaches returns the cancellation alone. `InTx` (source/postgres/tx.go) does:
pgx closes the connection of a statement it cancels, so the rollback fails with "conn closed", which
`pgconn.SafeToRetry` tells from a rollback the server refused.

The opposite holds for an error whose text the operator needs. A type that wraps only the cancellation is
written nowhere whatever its message says, so the update command joins a second error to it
(`unconfirmed` and `bounded` in source/daemon/daemoncmd/update.go).
