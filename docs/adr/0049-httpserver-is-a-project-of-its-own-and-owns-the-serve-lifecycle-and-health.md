# `httpserver` is a project of its own and owns the serve lifecycle and health

Status: accepted. It supersedes the placement in
`0084-the-http-server-kit-has-a-fixed-middleware-order-and-pluggable-auth.md`: the kit is a project,
not a package of `daemon`, and that record's rejected option "The kit as its own project" is
reversed. The rest of that record stands: the fixed middleware order, the authenticator, the
unauthenticated paths, hosts and origins, TLS, the logger, the limits and the error envelope, with
the changes under "The rule". It amends the Boundary paragraph of
`0025-health-is-checked-on-demand-with-distinct-liveness-and-readiness.md`, whose Health model and
wire contract stand but whose home moves, and the HTTP clause of
`0021-a-runner-starts-when-ready-and-reports-its-exit-through-done.md`, whose Runner contract stands
but whose serving mechanics move. It amends the `daemon` row of ADR-0003's table (the HTTP server
kit and health are no longer `daemon`'s).
`0065-a-host-runs-hosted-services-and-tasks-and-a-daemon-is-a-group-of-them.md`
amends it: `httpserver` requires `host`, and the Runner that wraps it is a Service of `httpserver`.
The code follows this record: that Runner is in `daemon`.

A service that is not a daemon, such as a web backend run in a container behind a proxy, needs the
same hardened `*http.Server`, the same probes and the same graceful stop, and must not take
`update`, `filelock`, `x/sys` and `x/crypto` with them. `go.vipengele.org/httpserver`, the project
`source/httpserver`, is that module. `daemon` requires it, so a daemon and a standalone service run
one implementation of each.

## The rule

- **A project.** `source/httpserver`, module `go.vipengele.org/httpserver`, tag
  `source/httpserver/vX.Y.Z`. It requires `commons` (for the clock) and no other sibling, and no
  module outside the standard library. The package `daemon/httpserver` is removed; nothing but its
  own tests imported it.
- **The serve lifecycle.** `httpserver` serves a `*http.Server` until its context ends: it binds
  `Addr` or takes a listener the caller bound, serves TLS with `ServeTLS` when `TLSConfig` is set and
  fails with `ErrNoCertificate` when it holds no certificate, recovers a panic in `Serve`, and on
  shutdown calls `Shutdown` within a grace period and `Close` when the grace ends first, with a
  `BaseContext` free of the start context's cancellation that is cancelled only once the **Drain**
  ends. It subscribes to no signal: the caller cancels the context, as in
  `0070-signals-are-registered-by-execute-and-injected-through-env.md`.
- **The Runner wraps it.** The HTTP Runner of `daemon` keeps the Supervisor contract of ADR-0021
  (`Start` returns once ready, `Done` and `Err`, stop before start, `Order`) and takes the binding,
  TLS and drain from `httpserver`. The behaviour ADR-0021 states is unchanged.
- **Health.** The Health model of ADR-0025, its checks, snapshot, vocabulary, execution rules,
  handler and wire contract, and the update-status types of ADR-0036, lives in the package
  `httpserver/health`. `daemon` keeps the Supervisor feed (`WithHealth`, `supervisor.live`,
  `supervisor.ready`, a Runner's `CheckHealth`) and the `status` command, which reads `/status`,
  decodes it into the `health` types and writes the envelope with `commons/envelope`, as the handler
  does. The handler's `/status` body and `status --json` stay byte-identical, pinned by tests on both
  sides.
- **The envelope.** The writer of the envelope of ADR-0014 (a flat object, `schema` first, two-space
  indent, a trailing newline) is the package `commons/envelope`, the one implementation. It is
  standard-library only and knows nothing of commands, so `cli/spec`, `cli/core`, `daemon` and
  `httpserver` all call it, for command output and for the HTTP bodies `httpserver` serves, its error
  responses and its `/status`. `cli/spec.WriteJSON` is removed and its callers call
  `envelope.Write`; the bytes are pinned once, in `commons`. `httpserver` requires `commons`, for this
  and for the clock, and no `cli/spec`.
- **Configuration.** `httpserver.New(handler)` returns a **Builder**: a chain of methods (`Addr`,
  `Logger`, `TLS`, `AllowedHosts`, `AllowedOrigins`, `CORS`, `CacheControl`, `Authenticator`,
  `BearerTokenFunc`, `UnauthenticatedPaths`, `ErrorHandler`, `Timeouts`, `MaxBodyBytes`) and `Build`,
  which returns the `*http.Server`, or `Serve`, which builds and serves. The first bad value is
  recorded and later calls do nothing, so `Build` returns the first error; a nil handler is reported
  before a recorded error. `Build` may be called again and builds each server from the recorded
  values, copying every list and cloning the TLS configuration, so two servers share nothing; the
  plain-HTTP exposure warning is logged on every `Build`. A builder is not safe for concurrent use.
  There is no option type; the exported middleware keep their signatures for a chain assembled by hand.
- **Request ID.** A middleware ahead of Recover, so the outermost of the chain after the step that
  stores the handlers and logger, reads a well-formed inbound `X-Request-Id` or generates one, sets it
  on the response and in the request context, and Recover and Log record it. It is outside Recover so
  that the log record of a panic carries the ID, and the ID survives the header clear Recover performs
  before its 500; it does nothing that can panic, and an inbound value that is not well-formed is
  replaced, never rejected. It is where telemetry attaches without changing the order of the checks.
- **Caching.** `SecureHeaders` sets `Cache-Control: no-store` by default. `CacheControl` replaces the
  value or, given an empty one, leaves the header to the handlers; the other security headers stay
  fixed.
- **CORS.** CORS is opt-in through `CORS`, on the origin allow-list of `AllowedOrigins`, never `*`;
  the builder fails unless that list and the allowed methods are non-empty. It echoes a matching origin
  with `Vary: Origin`, answers a preflight with 204 before authentication, since a preflight carries no
  credentials, and sends `Access-Control-Allow-Credentials` only when asked. It sits immediately after
  AllowOrigins and before RequireAuth. Off, the module behaves as ADR-0084 describes.
- **Rejections and the error handlers.** What a response to a refused request looks like is the
  service's to decide, not the kit's. Every refusal the kit makes (Recover's 500, AllowHosts' 421,
  AllowOrigins' 403, RequireAuth's 401, a `*RequestError` of `DecodeJSON`) is a **Rejection**: a
  status, a stable `code`, a message safe to show, the protocol headers its raiser requires
  (`WWW-Authenticate` on a 401 whose authenticator names a challenge), and the cause, which is never
  rendered. `LimitBody` caps the body and refuses nothing; the 413 comes from `DecodeJSON`'s
  `*RequestError`, or from the `*http.MaxBytesError` an error-returning handler returns. The codes keep
  the strings the kit has always written (`unauthorized` for a 401, `internal_error`,
  `misdirected_request`, `forbidden_origin`, `body_too_large`, `bad_request`,
  `unsupported_media_type`), and `forbidden` is the code of a 403 an application returns, since the kit
  authorizes nothing.

  The **Error handlers** form an ordered chain, as in Spring. Each has an order, lower first with ties
  by registration, says whether it handles a given rejection for a given request, and if so fills a
  response: a status, headers and optionally a body. A handler that declines passes the rejection to
  the next. The built-in handler, last, handles everything and writes the envelope, so the chain always
  answers; `ProblemDetails()` writes `application/problem+json` of RFC 9457 (`type` `about:blank`,
  `title`, `status`, `detail`, `instance`, the `code` and the request ID as extension members) and is
  ordered ahead of the built-in handler. A handler never receives the real writer or the original
  rejection: the kit gives it a copy, keeps its own snapshot of the protocol headers, and after the
  handler returns writes the response, sets `Cache-Control: no-store`, and sets the snapshot's headers
  over the handler's, so no handler can drop or replace a challenge. A final status that is a 3xx
  gets `no-store` and not the snapshot, which lets an authenticator answer an unauthenticated browser
  with a redirect. A handler that panics is logged and its rejection is answered by the built-in
  handler; a status outside 200 to 599 is replaced by the rejection's. Recover logs a panic's stack
  and never renders it, and a response already begun when a panic arrives is aborted with
  `http.ErrAbortHandler`, so a truncated body never looks complete.

  `Handler(func(w, r) error)` adapts an error-returning handler: a returned `*Rejection` is answered
  as it is, a `*RequestError` as the rejection it names, an `*http.MaxBytesError` as a 413, and any
  other error as a 500 whose text is logged and not rendered, all through the same chain; a handler that
  has begun its response is logged and not overwritten. A plain `http.Handler` writes its own response.
  The chain and the server's logger travel in the request context, stored by a first step that does
  nothing else, so nothing a refusal can come from runs before it; a chain assembled by hand falls back
  to the built-in handler and a logger that discards. There is no exported helper that writes an error
  without a request, since it could bypass the chain.
- **Authenticators in error handling.** Only an authenticator knows its scheme: a bearer token answers
  with `WWW-Authenticate`, a cookie session with a redirect to its login page. `Authenticator` takes
  a factory that receives the server reference, a **Binding**, and returns the authenticator. Each
  `Build` runs the factory once, so the Binding is the factory's only chance to register what its
  scheme needs: `ErrorHandler`, usually ordered ahead of the service's own, and `UnauthenticatedPaths`
  for the pages that start a session. The Binding is dead once the factory returns, and what it
  registered belongs to that `Build`. A session authenticator's handler redirects a navigational
  `GET` or `HEAD` that accepts `text/html` and declines the rest, so an API call falls through to the
  next handler, problem details, and a 401 without a `WWW-Authenticate` header, which a session
  authenticator's empty challenge produces, is an accepted deviation from RFC 9110 for browser
  sessions. An authenticator may instead implement `UnauthenticatedResponder` and answer the request
  itself, with no rejection raised: the kit sets `no-store` first and no `WWW-Authenticate`; `true`
  means the response was written; `false` means nothing was written and no header was set, and the kit
  then raises the 401 rejection. A recording writer enforces it: headers added before a `false` are
  removed, a write before a `false` is logged and kept, and a panic after a write aborts the
  response. A wrapper of an authenticator must forward `RespondUnauthenticated`, or the plain 401
  applies. The kit ships no redirect helper.

## Considered options

- **Keep the kit in `daemon` and add a standalone `Serve` there.** A service would import
  `go.vipengele.org/daemon` and inherit the whole daemon module graph to serve HTTP, which
  contradicts building a service with only this module for HTTP.
- **A second drain in `httpserver` with the Runner left as it is.** Two implementations of bind, TLS
  and drain that must be kept equivalent by hand.
- **`daemon/httpserver` kept as a re-export.** Two import paths for one thing, and `daemon` would
  carry the project through a layer that adds nothing.
- **A smaller health handler in `httpserver`, with `daemon`'s Health kept.** Two health models with
  one wire contract, which ADR-0025 rejected for the envelope writer.
- **Requiring `cli/spec` for `WriteJSON`.** It brings `x/mod`, `x/term` and a CLI contract project
  into a server's module graph for one function.
- **A second envelope writer inside `httpserver`.** The convention would live in two implementations
  that must stay byte-identical, which ADR-0025 rejected for the same writer.
- **Keeping `cli/spec.WriteJSON` as a delegate of the `commons` writer.** A second name for one
  function, left to be removed later; the callers move once.
- **CORS as exported middleware outside `New`'s chain.** A chain assembled by hand can put CORS
  outside the origin check or authentication, the mistake the fixed order prevents.
- **The kit renders its refusals in the envelope, with no seam.** A service that wants problem
  details, or its own code scheme, would rewrite every middleware or wrap the server, and rendering
  an error is the service's concern, not the transport kit's. This reverses the Errors clause of
  ADR-0084 (every rejection is the envelope), which stands only as the default handler.
- **An option list.** Every setting an option function that `New` applies, as ADR-0084 has it: no
  chaining, validation reported at one call and no place to hold what a factory registers.
- **One replaceable Error handler.** Two concerns cannot each contribute: an authenticator that
  redirects a browser and a service that wants problem details for the rest would have to be wrapped
  into one function by the service.
- **A login-redirect option, or a redirect decorator of the handler, in the kit.** The kit would
  decide the scheme of an authenticator it does not know; only the authenticator knows whether a
  failure is a challenge or a redirect, so it registers its own handler, or answers itself.
- **CORS with its own origin list.** The two lists can disagree, so a page is refused or is served a
  response it cannot read.

## Consequences

- **`daemon` has a breaking release.** Its Health types and `daemon/httpserver` move, at `v0`, so
  `daemon` releases a new minor with the requirement on `httpserver` at the version released with it.
- **`cli/spec` has a breaking change at `v0`.** `WriteJSON` is removed. Its callers in `cli/core` and
  `daemon` are changed with it, and `cli/spec` and `cli/core` carry the removal in their next
  releases, requiring `commons` at the version that holds `envelope`.
- **A new project needs its entries.** A component in `.lydite/components.yml`, a `gomod` entry in
  `.gt-repo.yaml`, a `use` line in `go.work`, and an entry in vipengele/go-vanity's registry, merged
  after the project's `go.mod` is on `main` and before its first release (ADR-0047).
