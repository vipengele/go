---
about: "an adapter module's sibling requires (commons, telemetry/core) may name tags older than the sibling APIs it imports; go.work builds it against the sibling directories, so a GOWORK=off go mod tidy fails while a require lags"
saw:
  - source/httpserver/telemetry/go.mod
  - source/daemon/telemetry/go.mod
---

An adapter module's `require` of `go.vipengele.org/commons` and `go.vipengele.org/telemetry/core` may
name tags older than the sibling APIs the module imports: `source/httpserver/telemetry` imports
`commons/redaction`, `Telemetry.Propagator` and `WithSpanErrorText`, which the tags it requires do not
carry. `go.work` builds the module against the sibling directories, so build and tests pass, while
`go mod tidy` with `GOWORK=off` fails for as long as a require lags behind the API in use. The release
pull request moves the requires to the planned versions (ADR-0053), as for `source/daemon/telemetry`.
