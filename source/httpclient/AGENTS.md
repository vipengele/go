# httpclient

`go.vipengele.org/httpclient`: an HTTP client built as a chain of Filters ending in an Engine, over
one seam, `Transport` (the method set of `http.RoundTripper`, so a `RoundTripper` is a `Transport`
with no adapter). Read `doc.go` and `transport.go` first. It requires `resilience` and `commons`, each
required at its last tag and developed through the root `go.work` (ADR-0053), and its tests
double the wire with `httpclienttest`, the scripted `Transport` (ADR-0048). The policy Filters build on `resilience`
(ADR-0093).

## Commands (run from `source/httpclient`)

```bash
go build ./...
go vet ./...
go test -race -shuffle=on ./...
gofmt -l .
golangci-lint run
go mod tidy
```

## Gotchas

- `depguard` in `.golangci.yml` allows the standard library, this module,
  `go.vipengele.org/resilience`, `go.vipengele.org/commons/clock`,
  `go.vipengele.org/commons/execctx` and `go.vipengele.org/commons/logging`, nothing else (not
  `commons/redaction`, tests included), and
  `gochecknoglobals` is on: defaults are built by functions (`defaultTransport()`), never package
  variables.
- Every `Transport` meets three obligations (`transport.go`): honour the request context, leave
  closing the response body to the caller, and never modify the request (send a clone). An error
  comes with a nil response.
- `New` installs the `execution-context` Filter (`execctx.go`, `OrderExecutionContext` 150) in the
  config's chain before the options run, so `With` keeps it and a `WithFilter` of that name is the
  one way to replace it; a consumer Filter on order 150 makes `New` fail with a
  `*DuplicateOrderError`. It clones the request and sets `X-Correlation-Id` (the Correlation
  ID), `X-Upstream-Id` (the node's ID) and `X-Upstream-Service` (its service name) from the context,
  removing a caller-set header the context has no value for, outside retry so every attempt carries
  the same values. `CheckRedirect` never strips them: they follow every redirect, to another
  authority too, on purpose, so third parties can find the Correlation ID in their logs.
- Every `Client` logs each call, to `logging.Default()` without `WithLogger` (`logging.go`).
  `logCalls` wraps the whole chain and writes the record; `probeSends` wraps the Engine inside every
  Filter, counting sends and capturing the request's headers and body, and finds its call through
  the context, so a Filter that replaces the request's context leaves the send uncounted. A send the
  Engine refuses with a `*ConfigError`, or whose context had already ended, is not counted. Bodies
  are copied as they are read (`logbody.go`), never read ahead, so with `ResponseBody` the record
  waits for `Close` and a body never closed gets none. Redaction is the logger's alone: headers and
  bodies go through `logging.Headers` and `logging.Content`, and a logger with no rules writes them
  as given. Every record holds the escaped path in `http.path` and the query, when
  there is one, in `http.query`, and `err` names the URL whole. `loggedError` gives a `*url.Error` whose
  cause quotes a header the cause the Engine gives it. `send` refuses a bad
  URL, a `Host` header or a request that fails to build before the chain, with no record. The
  `ClientCredentials` token request goes through its own `Transport`, logged only when that is a
  `Client` (`WithClientCredentialsTransport`).
- `Engine` sends `req.Clone(...)` through an `*http.Client`, so the client's `CheckRedirect`, `Jar`
  and `Timeout` apply beneath every Filter. `NewEngineWithRedirects` is the default Engine under the
  caller's `CheckRedirect`, which replaces `RedirectPolicy` whole (a nil one panics). `NewEngine` builds its own `http.Transport` with
  `http.DefaultTransport`'s settings rather than cloning the global, which any package can replace.
- `RedirectPolicy.CheckRedirect` gets `via` with the original request at `via[0]`, so
  `MaxRedirects` is exceeded when `len(via) > MaxRedirects`, a `*RedirectLimitError`. It compares a redirect's host and
  authority with the original request, and its scheme with the previous hop: an https hop to a
  non-https URL is refused unless `AllowInsecureDowngrade`, whether or not `AllowOtherHosts` is
  set. Hostnames fold case only when both are ASCII; an IPv6 zone compares exactly. A redirect is
  to another authority when its URL authority (scheme, hostname and effective port: the port as written,
  never read as a number, since `ProxyFromEnvironment`'s NO_PROXY match compares it as written,
  and only an absent port takes 80 or 443) or its HTTP authority (`Request.Host` when set, which
  net/http leaves empty on an absolute redirect) differs from the original request's. Lowercase
  `localhost` is another authority from any other spelling (`LOCALHOST`), though the same host:
  `ProxyFromEnvironment` bypasses the proxy for the exact literal `"localhost"` only. A followed
  redirect to another authority has Authorization, Proxy-Authorization, Www-Authenticate,
  Proxy-Authenticate, Cookie, Cookie2, Referer and X-Amz-Security-Token (the AWS session token,
  which net/http forwards to any host) deleted under every stored key that
  canonicalises to one of them (net/http copies headers under their stored keys, so `Header.Del`
  misses a lowercase key); net/http keeps them for the same hostname on another port, for a
  subdomain and across a scheme change; the scheme is part of the authority, so a downgrade allowed
  by `AllowInsecureDowngrade` to the same host and port also loses them and refuses a body replay. net/http sets each hop's Referer from the previous hop's URL, query included, before
  `CheckRedirect`, so a redirect leaving the previous hop's authority also loses Referer, even on
  a return to the original authority; a Referer a followed redirect keeps is cut at its first `#`
  under every stored key that canonicalises to Referer, into a new slice (net/http shares one
  header slice across hops), so it never carries a fragment. A followed redirect whose URL
  authority differs from the original request's has `req.Host` emptied: net/http keeps the previous
  hop's `Host` on a Location without a scheme when it differs textually from the URL host, and
  `Client.send` looks up jar cookies by `req.Host` after `CheckRedirect`, so without an Engine
  (whose clone's `Host` is already empty) a kept `Host` would send the original host's jar cookies
  to the other host. `RedirectBodyError` `From`/`To` are host:port, prefixed with the lowercased
  scheme only when the host:port is equal and the schemes differ. A redirect replaying a body to another authority is refused
  with a `*RedirectBodyError` unless `AllowOtherHosts`; a redirect replaying the body of an
  original request that declares trailers is refused with one always, `AllowOtherHosts` or not:
  the trailer values live in the caller's `Trailer` map, which net/http may still be writing for
  the first hop, and they may carry a credential. The Engine shares that map with the first hop
  only (`Clone` copies it, and the body sets the values at EOF on the caller's map), and records
  `len(req.Trailer) > 0` in the clone's context before sending, which every hop shares; the policy
  reads that record; without an Engine a request whose `Trailer` field is a non-nil map, empty or
  not, counts as declaring trailers (`via[0].Trailer != nil` reads the field, never the map the
  body writes, so it does not race). net/http calls `GetBody` before `CheckRedirect`, so on a
  replaying redirect the factory runs first and its error, wrapped in `*url.Error`, is returned
  instead of a `*RedirectBodyError`; it is called synchronously with no context, so the request's
  context does not interrupt it, and a `GetBody` that can block bounds its own work. Error
  `Location`s, `StatusError.URL`, the token errors' `Endpoint` and the Engine's `*url.Error` name the URL
  whole, since a request URL is trusted to carry nothing private (`docs/THREAT_MODEL.md`); net/http masks
  a password in the last. In the Engine's `*url.Error` (`fixedCause`), causes that quote an invalid request header or trailer field
  (`net/http: invalid header field`/`invalid trailer field`, checked before the response cases,
  whose HTTP/2 texts it contains), a request `Upgrade`, `Transfer-Encoding` or `Connection` header
  HTTP/2 refuses (`invalid Upgrade`/`Transfer-Encoding`/`Connection request header`, with or
  without `http2: `), a malformed response header (an HTTP/1 line, or over
  HTTP/2 a field name: `invalid header field name`/`value`, `invalid pseudo-header`), the status line
  (`malformed HTTP response`/`status code`/`version`), a Content-Length (`bad Content-Length`,
  `invalid empty Content-Length`, `multiple Content-Length headers`), a Transfer-Encoding (`unsupported transfer encoding`,
  `too many transfer encodings`) or an HTTP/2 GOAWAY's debug data
  (`server sent GOAWAY and closed the connection`) are replaced. A replacement keeps the cause's
  `Timeout()` and its matches of `context.DeadlineExceeded` and `context.Canceled` (an unexported
  error type; `http.Client.Do` gives a request its `Timeout` ends the first two), so
  `url.Error.Timeout()` and `errors.Is` still answer. The default Engine's transport
  answers a CONNECT the proxy refuses with an error naming only the status
  (`OnProxyConnectResponse`), since net/http reports the proxy's reason phrase as the error text;
  a `NewClientEngine` client's Transport reports it unless its own `OnProxyConnectResponse` fails
  the CONNECT first.
  The redaction covers only the
  error `RoundTrip` returns, and the owning terminals (`Text`, `Do`, `JSON`), `RetryOutcome.Body` and a status error's
  `BodyErr` redact the error of reading the body the same way (net/http's malformed trailer error,
  which quotes the line over HTTP/1 and the field name over HTTP/2 (`invalid header field
  name`/`value`, `invalid pseudo-header`), and the GOAWAY error become fixed errors). The text is
  checked before the context passthrough: net/http's client timeout wraps a read error in one that
  matches `context.DeadlineExceeded` and keeps its text, so a redacted error that matches
  `context.DeadlineExceeded` or `context.Canceled` wraps that sentinel. The body of `Response` is the caller's
  to read, so its read error can quote a response line; a caller logging it redacts it itself. For a caller's own client, set `CheckRedirect` to the policy's method before
  `NewClientEngine`.
- `Chain` places Filters by `Order`, the lower outermost (the `Order*` bands in `filter.go`). Two
  Filters on one order are refused with a `*DuplicateOrderError` unless each is an `OrderSharer`
  reporting true. A Filter added under an existing name replaces it. Nil Filters and empty names
  are kept by `Add` and refused by `Build` as a `*ConfigError`.
- Request-scoped values go through `Attributes` in the context (`WithAttributes`, typed `Key[T]`,
  compared by name). A nil stored through a `Key[T]` is present only for a `Key[T]`; any other key
  of that name, `Key[any]` included, gets `(zero, false)`. A retrying Filter records the attempt with `WithAttempt` on a context derived
  per attempt.
- The policy Filters sit at `OrderRetry` 1000, `OrderCircuitBreaker` 1100, `OrderRateLimiter` 1200,
  `OrderTimeout` 1300 and `OrderBulkhead` 1400. A direct constructor names its Filter
  `<policy>/<kind>` (`filterName`), keeping a name that already ends in `/<kind>`, as a `PolicySet`
  names its policies: policies of different kinds sharing a name each keep their Filter, and two
  Filters of one kind on one policy name replace each other. The `...By` Filters are named after
  their kind. `WithPolicySet`
  takes the kinds a set holds under a name when the option is applied; `WithPolicySetBy` resolves
  per request, and each name the namer returns creates policies the set keeps, so a namer names a
  host or a service, never a URL. A host namer is bounded only when the program chooses the hosts
  (through `WithBaseURL`, say); one fed URLs the caller does not control maps them to a fixed set
  of names with a shared fallback and normalises the host (lower case, no port). A Filter whose option reports an error makes `New` and `With`
  fail with a `*ConfigError`.
- The retry Filter retries a failed attempt (an error, or a 5xx, 408 or 429) only for a safe
  method, an `Idempotency-Key` header or the `Idempotent` attribute, with a replayable body, never
  after a `*resilience.RefusalError` that is not a timeout or a config error, and not when
  `Retry-After` (seconds or a date) exceeds the 30 s ceiling. It returns the last response when
  the attempts run out and records `Attempts`; the breaker records `CircuitState`. A request
  whose `Trailer` field is non-nil is sent once, its one attempt sharing the caller's map: the body
  writes the trailer values to it at EOF, while a further attempt's `Clone` would iterate it. A
  refused redirect (`RedirectHostError`, `RedirectSchemeError`, `RedirectBodyError`,
  `RedirectLimitError`) is never retried. `WithRetryClassifier` decides per attempt in place of the
  status, method and `Retry-After` rules, but cannot override those refusals, policy and config
  errors, an ended context, replayability, trailers or the attempt limit. It runs inside the attempt
  under the policy's context, and settles, with the Filter's rules, one
  verdict per attempt (`retryVerdict`). The call keeps it, not the attempt's error, which a policy can
  replace, and `attempt` sends nothing against it whichever policy asks for another.
  `RetryOutcome.Body` returns nothing for a 101, whose upgraded connection no context interrupts:
  the classifier decides on it by status and headers.
  An answer it retries is a failure to a breaker composed into the retry policy; a
  `CircuitBreakerFilter` beneath judges the response by itself, without the decision. A response
  the Filter does not return is closed unread (`discard`), never drained: a read can block on a
  stalled peer with no deadline to end it, and net/http reads a short remainder in the background
  after the close, so an HTTP/1 connection is still reused, though a retry sent with no wait can
  start before the connection is back in the pool.
- A circuit breaker leaves a caller's cancellation uncounted only when the error matches
  `ctx.Err()`, and net/http fails a send whose context has a cause with the cause alone. So the
  breaker Filter and the retry attempt pass a send's error through `withContextError`, which adds
  `ctx.Err()` to it. A cause the Engine replaces (`fixedCause`) is gone from the chain by then, so
  `redactSendError` makes the replacement match `ctx.Err()` itself, by the same test
  (`endedByCaller`). Neither does so when the context's cause is an `*attemptEnd`: the retry attempt cancels
  its context with one when its own policy, such as a composed timeout, ended the attempt, and a
  breaker beneath judges that error by itself. The error cannot tell the two apart, since a caller's
  cancellation can carry a sibling request's timeout refusal. The attempt returns the plain cause, so
  an `*attemptEnd` never leaves the retry Filter.
- The timeout and bulkhead Filters use `Deadline` and `Acquire` rather than `Do`, because `Do`
  ends the context or frees the place when the call returns, with the body still unread. The
  deadline and the place are released when the response body is closed, or at once on an error or
  a discarded response.
- A status error's `Response` is a copy: its body is buffered (at most the error-body cap) and its
  `Request` holds the method and the URL alone, with no headers and no redirect chain. A body longer than the cap sets `Truncated` and keeps any Content-Encoding, so
  it is not decodable; a HEAD answer keeps the upstream Content-Length. A Content-Length above the
  cap is read only to the cap, and a body read error is kept as `BodyErr`.
- An absolute request URL is accepted only with the base URL's scheme and authority (hostname and
  effective port); a path is appended to the base URL's path and refused with a `.` or `..` segment.
- A `Host` header from `Header` or `WithHeader`, in any case, is refused by `send` with a
  `*ConfigError` (`Field` `"Header"`) before anything is built or sent. `send` never sets
  `req.Host`: the URL check covers only `req.URL`, and `http.ProxyFromEnvironment` addresses a plain
  HTTP request to its forward proxy by `req.Host`, so a Host override could carry the request and
  its `Authorization` to another origin.
- `Engine.RoundTrip` refuses a request whose `req.Host` is set and differs from `req.URL`'s
  authority (hostname and effective port, compared as the redirect policy does) with a
  `*ConfigError` (`Field` `"Host"`) and a nil response, before sending: an Engine installed as
  another `http.Client`'s Transport gets the caller's `req.Host`, which `send` never sees. It
  refuses a request whose `req.URL.Opaque` is set with a `*ConfigError` (`Field` `"URL"`): net/http
  writes the request target from the opaque text (`scheme:Opaque` for one starting with `//`) and
  does not rebuild it for a forward proxy, so the target escapes the Host check. Every refusal closes
  a non-nil `req.Body`, as the `RoundTripper` contract requires. An accepted Host is sent as the
  URL gives it: the clone's `Host` is emptied, because net/http keeps a `Host` that differs
  textually from `URL.Host` across a redirect to a Location without a scheme and looks up jar
  cookies by `Host`, which would address that redirect, and its cookies, by the original authority.
- No body method takes an `io.Reader`, which can be read once: `BodyJSON` and `BodyBytes` hold their
  bytes, and `Body(fn, ct)` calls `fn` to re-open the body for each replay.
- A size cap of 0 selects the default (10 MiB response, 64 KiB error body) and a negative cap
  disables it. Every body the client returns is capped at `MaxResponseBytes`; the Content-Length
  refusal applies only below 400 and not to a response without a body (to a HEAD request, or of
  status 204 or 304), whose Content-Length describes a representation that is not sent, and `Response` on a status of 400 or above streams the body under
  the cap and returns no error.
- `JSON` decodes one value with a `json.Decoder`, which buffers ahead: bytes after the first value
  are not decoded or checked, and the terminal closes the body without reading the rest, though the default Engine's transport
  may read and discard a bounded remainder on close to reuse the connection. The cap bounds the
  bytes delivered to the caller, not those the transport reads.
- The client sets no overall deadline and the default Engine has no timeout: the caller's context
  bounds the whole exchange, response body reads included, so examples and callers pass a context
  with a deadline. An upgrade (101) needs a client without `Timeout`: net/http wraps the body in a
  timer body exposing only Read and Close, hiding Write and CloseWrite, and the Timeout stops
  bounding the upgraded connection, which the ctx passed to `Response` bounds. Over TLS the close
  sends close_notify first, which can delay it by up to 5 seconds against a peer that stopped reading.
  Closing an HTTP/2 body with unread data (`statusError` at the cap, `Response`'s closing) takes the
  connection write lock to return flow control before it looks at the context, so against a stalled
  connection writer the close can block past the context deadline; documented, with no timeout added.
  A body read that returns flow control (WINDOW_UPDATE) takes the same write lock before it looks at
  the context, so a read can also block past the deadline on a stalled writer; documented, likewise.
- The auth Filter (`oauth2.go`) binds one origin per instance, the one `WithOAuth2BoundOrigin`
  names or else the base URL of the Client of its first request; a Client on another base URL
  sharing the Filter sends with no token. `Client.RoundTrip` binds the Client's own base URL the
  same way, replacing one a context inherits from an enclosing Client (`requestBaseURLKey`). The
  token call goes through the `TokenSource`'s own `Transport`, outside any chain, so it meets no
  auth Filter and no retry.
- The single-flight token refresh is hand-written: `depguard` forbids `golang.org/x/sync`. The
  refresh deadline uses the injected clock's `AfterFunc` and cancels with an explicit cause, because
  `context.WithTimeout` reads the system clock and a fake clock would never end it. A timed-out
  refresh keeps running in the background, so the source and the store are called under a
  one-slot `worker` channel, read and replaced only under the mutex: the next refresh waits for
  it, and fails at its own timeout without calling either. A refresh starting once the holder has
  held the slot `oauth2AbandonAfter` (3) refresh timeouts, on the injected clock, replaces the
  channel with a fresh one; each refresh releases the channel it took, never `a.worker`, and the
  holder is recorded (`holding`, `holderSince`, read from the clock after the send succeeds and
  before the mutex is taken) only after it took the slot, so neither a refresh between the two nor
  the time it waited for the slot counts towards abandoning it. A token the source returns after
  the timeout is not saved (`obtain` checks `flight.completed` under the mutex before the Save, and
  sets `saving` there). A holder with `saving` set is never abandoned, so Saves stay serialised and a
  Save that never returns stops refreshes. Only one abandoned holder runs at a time: `abandoned`
  names its channel, no slot is replaced while it is set, and `release` clears it, so two source calls that never
  return stop refreshes until the abandoned one returns.
- `clocktest.Manual` runs `AfterFunc` callbacks synchronously inside `Advance`, so a callback never
  calls `Advance`, and the Filter's mutex is never held across one.
- The concurrency tests of the auth Filter use a hand-written `TokenSource` that blocks, since
  `httpclienttest` returns each scripted step at once and cannot hold a refresh open.

- `telemetry/` — not a package of this module: the nested project `go.vipengele.org/httpclient/telemetry`
  (ADR-0060), with its own `go.mod`, tags `source/httpclient/telemetry/vX.Y.Z` and `AGENTS.md`. It
  adapts the client to `telemetry/core` through `otelhttp` and requires this module; this module
  never imports it, so it stays free of the OpenTelemetry SDK. `./...` run here leaves it out:
  build, test and lint it from `source/httpclient/telemetry`.
