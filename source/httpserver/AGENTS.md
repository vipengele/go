# httpserver

`go.vipengele.org/httpserver`: the HTTP server kit. `New(handler)` returns a fluent `Builder`
(`Addr`, `Logger`, `TLS`, `AllowedHosts`, `AllowedOrigins`, `CORS`, `CacheControl`, `Authenticator`,
`BearerTokenFunc` (token func and the `securityctx.Principal` it authenticates as), `UnauthenticatedPaths`, `ErrorHandler`, `Timeouts`, `MaxBodyBytes`) and `Build(ctx)`
wraps the handler in a fixed chain of hardening middleware (request ID, recover, log, secure headers,
host and origin allow-lists, CORS when configured, authentication when configured, body limit), sets conservative timeouts and limits, and returns the `*http.Server` (ADR-0026, ADR-0049):

```go
srv, err := httpserver.New(h).Addr(":8080").BearerTokenFunc(tok, securityctx.User("svc")).UnauthenticatedPaths("/livez").Build(ctx)
```

Every refusal is a `Rejection` answered by `Reject` through an ordered chain of `ErrorHandler`s
(`ProblemDetails()` for RFC 9457, the envelope as the fallback); `Handler` adapts a
`func(w, r) error` so its errors go through the same chain.

`Authenticate` returns the `securityctx.Principal` the request runs as; `RequireAuth` establishes a security
context for it, so the handler sees it while the `Log` access and `Recover` panic records carry none
(`RequireAuth` sits inside both).

An `Authenticator` that also implements `UnauthenticatedResponder` answers a refused request itself
(`RespondUnauthenticated` returns true once it wrote the response, false with nothing written to let the
401 `Rejection` through); `Static(a)` suffices. `RequireAuth` finds it by type assertion, so a wrapper that
embeds `Authenticator` hides it and must forward `RespondUnauthenticated`.

`RequestID(ctx)` returns the ID `Build`'s chain gave the request (a well-formed inbound `X-Request-Id`
or 32 random hex digits), held as the `request_id` property of the execution context node the same
middleware starts (`execctx.ContinueFrom`; closed by `defer`, so a panic closes it too). Every request
is a unit of work: it continues the one valid `X-Correlation-Id` or starts a new Correlation ID, never
inheriting the base context's, which all requests share. The one valid `X-Upstream-Id` becomes the
Remote parent and the `upstream_id` property, and `UpstreamServiceKey()` names the property holding the
one valid `X-Upstream-Service`. Invalid, empty or repeated values of any of the three are ignored, never
rejected, and all are accepted from any client without authentication: they are labels that never
decide access or identify the caller. `CORS` is opt-in, answers only the `AllowedOrigins`, never `*`, and sits
behind `AllowOrigins` and ahead of `RequireAuth`; `Build` fails without origins or methods.
`CacheControl` replaces the `no-store` of `SecureHeaders`, never that of a refusal.

`Serve(ctx, srv, grace)` and `ServeListener` serve until `ctx` ends, then `Shutdown` within the grace
and `Close` when it ends first (`ErrDrainTimeout`); `Builder.Serve` is `Build` then `Serve`.
`Start`/`StartListener` return a `Running` (`Done`, `Err`, `Stop`) once bound. They bind, pick
`ServeTLS` by `TLSConfig` (`ErrNoCertificate` without one), detach `BaseContext` from the start
context's cancellation and security context until the drain ends, recover a panic in `Serve` into a `*PanicError` and handle no signal.

A rejected value is recorded and `Build` returns the first error. Read `doc.go` first. It requires `go.vipengele.org/commons` for the
error envelope, the clock and the redacting logger, and nothing beyond the standard library. `Logger` takes a
`*logging.Logger` from `go.vipengele.org/commons/logging` (ADR-0051), never a `*slog.Logger`; a nil one is an
error, and without it nothing logs.

`health` (`go.vipengele.org/httpserver/health`) is the Health model of ADR-0025 and ADR-0049:
`health.New(opts...)` (`WithCheckTimeout`, `WithClock`, `WithUpdateReporter`), `Add`, `AddAll`
(all or none), `Snapshot`, `SnapshotOf(ctx, kinds...)` (only those kinds, never the
`UpdateReporter`) and `Handler` for `/livez`, `/readyz` and `/status`. Its JSON keys, the `/status`
envelope written with `envelope.Write` and `daemon`'s `status --json` are one wire contract, pinned
by tests on both sides.

A check, and the `UpdateReporter`, has one run at a time, shared by concurrent snapshots and ending at
the check timeout: its context carries the starting caller's values, never that caller's cancellation
or security context, so a dropped probe fails no other caller's (ADR-0025).

## Commands (run from `source/httpserver`)

```bash
go build ./...
go vet ./...
go test -race -shuffle=on ./...
gofmt -l .
golangci-lint run
go mod tidy
```

## Gotchas

- `depguard` in `.golangci.yml` allows the standard library, `go.vipengele.org/commons/envelope`,
  `go.vipengele.org/commons/clock`, `go.vipengele.org/commons/logging`, `go.vipengele.org/commons/securityctx` and this module, nothing else, with
  `go.vipengele.org/commons/clock/clocktest` in tests only, and `gochecknoglobals` is on: defaults
  are built by functions, never package variables.
- The middleware order `Build` installs is fixed and each position has a reason (`doc.go`); a change to it
  is a change to what every rejected request looks like.
- `go.mod` requires `commons` at a tag, with no `replace`; the root `go.work` builds it against
  `source/commons` in the checkout (ADR-0053).

- `telemetry/` — not a package of this module: the nested project `go.vipengele.org/httpserver/telemetry`
  (ADR-0060), with its own `go.mod`, tags `source/httpserver/telemetry/vX.Y.Z` and `AGENTS.md`. It
  adapts the server `Build` returns to `telemetry/core` through `otelhttp` and requires this module;
  this module never imports it, so it stays free of the OpenTelemetry SDK. `./...` run here leaves it
  out: build, test and lint it from `source/httpserver/telemetry`.
