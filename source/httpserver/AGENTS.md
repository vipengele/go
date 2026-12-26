# httpserver

`go.vipengele.org/httpserver`: the HTTP server kit. `New(handler)` returns a fluent `Builder`
(`Addr`, `Logger`, `HostedBy`, `TLS`, `AllowedHosts`, `AllowedOrigins`, `CORS`, `CacheControl`, `Authenticator`,
`BearerTokenFunc` (token func and the `securityctx.Principal` it authenticates as), `UnauthenticatedPaths`, `ErrorHandler`, `Timeouts`, `MaxBodyBytes`) and `Build(ctx)`
wraps the handler in a fixed chain of hardening middleware (request ID, recover, log, secure headers,
host and origin allow-lists, CORS when configured, authentication when configured, body limit), sets conservative timeouts and limits, and returns the `*http.Server` (ADR-0084, ADR-0049):

```go
srv, err := httpserver.New(h).Addr(":8080").BearerTokenFunc(tok, securityctx.User("svc")).UnauthenticatedPaths("/livez").Build(ctx)
```

Every refusal is a `Rejection` answered by `Reject` through an ordered chain of `ErrorHandler`s
(`ProblemDetails()` for RFC 9457, the envelope as the fallback); `Handler` adapts a
`func(w, r) error` so its errors go through the same chain.
A `Rejection`'s `Errors` (`FieldError`: `In`, `Path`, `Message`) are written by `ProblemDetails()` as `errors`,
never by the envelope. Each `Message` reaches the client; `Error()` leaves `Errors` out, since a message may
quote what the client sent. `CodeNotFound` and `CodeMethodNotAllowed` are for handlers: the kit never raises
them.

`Authenticate` returns the `securityctx.Principal` the request runs as; `RequireAuth` establishes a security
context for it, so the handler sees it while the `Log` access and `Recover` panic records carry none
(`RequireAuth` sits inside both).

An `Authenticator` that also implements `UnauthenticatedResponder` answers a refused request itself
(`RespondUnauthenticated` returns true once it wrote the response, false with nothing written to let the
401 `Rejection` through); `Static(a)` suffices. `RequireAuth` finds it by type assertion, so a wrapper that
embeds `Authenticator` hides it and must forward `RespondUnauthenticated`.

A handler given to `New` that implements `ServerConfigurer` configures the server at `Build`:
`ConfigureServer(ctx, ServerInfo)` returns a `HandlerConfig` with the handler to serve, error handlers (on a
tie after the `Builder`'s, ahead of the authenticator's) and an `Unauthenticated` predicate. A non-nil
predicate alone decides which requests skip authentication: both `UnauthenticatedPaths` lists are then
ignored (`Build` logs a Warn with the paths when the server authenticates and any are listed), and the
canonical-path rule does not apply. It must match exactly as the handler routes, and return false when
unsure, or it opens a secured route (ADR-0067). It is asked before any middleware inside the returned handler
runs, so it must decide on the request as that middleware leaves it. `Build` finds the interface by type
assertion, so give `New` the configurer itself: a wrapper without the method hides it, and the `ServeHTTP` of
one that has it, by embedding or forwarding, is never called. A configurer puts its middleware around the
handler it returns.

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

`NewService(srv)` and `NewListenerService(srv, l)` make a server a `host.Service` of
`go.vipengele.org/host`, named `http` unless `WithName` says otherwise, with Order `DefaultHTTPOrder`.
`Builder.HostedBy(h)` has a successful `Build` add `NewService(srv)` to `h` as its last step, and log to
`h.Logger()`, read at `Build` time, unless `Logger` was given. Call `Build` in a `Configure` step to get
the Host's configured logger. `Builder.Serve` is an error on a hosted builder, the drain has the Host's
one grace period, and a hosted builder is built once per Host: a second server, or one in a
`host.Group`, is built unhosted and added with `NewService(srv, WithName(...))`.

A rejected value is recorded and `Build` returns the first error. Read `doc.go` first. It requires `go.vipengele.org/commons` for the
error envelope, the clock, the execution and security contexts and the redacting logger, and
`go.vipengele.org/host` for the lifecycle, which brings `go.vipengele.org/config` and a YAML library
with it. `Logger` takes a
`*logging.Logger` from `go.vipengele.org/commons/logging` (ADR-0051), never a `*slog.Logger`; a nil one is an
error, and without it nothing logs unless the builder is hosted.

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
  `go.vipengele.org/commons/execctx`, `go.vipengele.org/commons/clock`, `go.vipengele.org/commons/logging`,
  `go.vipengele.org/commons/securityctx`, `go.vipengele.org/host` and this module, nothing else, with
  `go.vipengele.org/commons/clock/clocktest` in tests only, and `gochecknoglobals` is on: defaults
  are built by functions, never package variables.
- The middleware order `Build` installs is fixed and each position has a reason (`doc.go`); a change to it
  is a change to what every rejected request looks like.
- `go.mod` requires `commons` and `host` at tags, with no `replace`; the root `go.work` builds them
  against `source/commons` and `source/host` in the checkout (ADR-0053).

- `telemetry/` — not a package of this module: the nested project `go.vipengele.org/httpserver/telemetry`
  (ADR-0060), with its own `go.mod`, tags `source/httpserver/telemetry/vX.Y.Z` and `AGENTS.md`. It
  adapts the server `Build` returns to `telemetry/core` through `otelhttp` and requires this module;
  this module never imports it, so it stays free of the OpenTelemetry SDK. `./...` run here leaves it
  out: build, test and lint it from `source/httpserver/telemetry`.
- `openapi/` — not a package of this module: the nested project `go.vipengele.org/httpserver/openapi`
  (ADR-0060), with its own `go.mod`, tags `source/httpserver/openapi/vX.Y.Z` and `AGENTS.md`. It
  serves the operations of OpenAPI 3.1 documents through this module (ADR-0067); this module never
  imports it, so it stays free of the OpenAPI libraries. `./...` run here leaves it out: build, test
  and lint it from `source/httpserver/openapi`.
