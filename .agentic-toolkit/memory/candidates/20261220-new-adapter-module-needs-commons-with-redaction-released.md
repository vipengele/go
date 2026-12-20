---
about: "an adapter module that imports commons/redaction cannot pass a GOWORK=off go mod tidy until commons is released with that package; the workspace builds it meanwhile"
saw:
  - source/httpserver/telemetry/go.mod
  - source/daemon/telemetry/go.mod
---

`source/httpserver/telemetry/go.mod` requires `go.vipengele.org/commons` v0.5.0 and
`go.vipengele.org/telemetry/core` v0.0.2 while it imports `commons/redaction` (added after the
commons v0.5.0 tag) and `Telemetry.Propagator` / `WithSpanErrorText` (added after core v0.0.2). `go mod tidy`
with `GOWORK=off` therefore fails until those siblings are released, as `source/daemon/telemetry` already
is with commons v0.4.0; the release pull request moves the requires (ADR-0053), and `go.work` builds
the module against the sibling directories until then.
