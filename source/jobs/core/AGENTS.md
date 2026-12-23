# jobs/core

`go.vipengele.org/jobs/core`: the model, the `Store` and `Waker` seams, the `Authenticator`, the
wire contract, an in-memory store and the conformance suite every store runs, of the jobs group
(ADR-0053). Read `doc.go` first. Every other project of `source/jobs` requires it, and it requires
no adapter, so nothing here knows Google, a database driver or an HTTP server.

## Commands (run from `source/jobs/core`)

```bash
go build ./...
go vet ./...
go test -race -shuffle=on ./...
gofmt -l .
golangci-lint run
go mod tidy
```

## Gotchas

- A Job carries the Correlation ID of whatever queued it: the caller passes it in
  `CreateJobRequest.correlationId`, a `Store` refuses one `execctx.ValidID` refuses
  (`CreateJobInput.Validate`), and none stays none. A Job worker runs each claimed Task under
  `execctx.ContinueFrom(ctx, "", job.CorrelationID)` (`Granted.CorrelationID`) and calls the
  returned `done`; an empty ID starts a new one for that run.
- `depguard` in `.golangci.yml` allows the standard library, this module and `go.vipengele.org/commons` (the
  `securityctx.Principal` every `Authenticator` returns), nothing else, and
  `gochecknoglobals` is on: defaults are built by functions, never package variables.
- A sibling is required at its tag in `go.mod` and resolved through `go.work`, never with a
  `replace`; require one only when a package imports it.
