# httpclient

`go.vipengele.org/httpclient`: an HTTP client built as a chain of Filters ending in an Engine, over
one seam, `Transport` (the method set of `http.RoundTripper`, so a `RoundTripper` is a `Transport`
with no adapter). Read `doc.go` and `transport.go` first. It has no sibling dependency, and its
tests double the wire with `httpclienttest`, the scripted `Transport` (ADR-0048).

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

- `depguard` in `.golangci.yml` allows the standard library and this module, nothing else, and
  `gochecknoglobals` is on: defaults are built by functions (`defaultTransport()`), never package
  variables.
- Every `Transport` meets three obligations (`transport.go`): honour the request context, leave
  closing the response body to the caller, and never modify the request (send a clone). An error
  comes with a nil response.
- `Engine` sends `req.Clone(...)` through an `*http.Client`, so the client's `CheckRedirect`, `Jar`
  and `Timeout` apply beneath every Filter. `NewEngine` builds its own `http.Transport` with
  `http.DefaultTransport`'s settings rather than cloning the global, which any package can replace.
- `RedirectPolicy.CheckRedirect` gets `via` with the original request at `via[0]`, so
  `MaxRedirects` is exceeded when `len(via) > MaxRedirects`. It compares a redirect's host and
  authority with the original request, and its scheme with the previous hop: an https hop to a
  non-https URL is refused unless `AllowInsecureDowngrade`, whether or not `AllowOtherHosts` is
  set. Hostnames fold case only when both are ASCII; an IPv6 zone compares exactly. A redirect is
  to another authority when its URL authority (hostname plus effective port, read as a number) or
  its HTTP authority (`Request.Host` when set, which net/http leaves empty on an absolute
  redirect) differs from the original request's. A followed redirect to another authority has
  Authorization, Proxy-Authorization, Www-Authenticate, Proxy-Authenticate, Cookie, Cookie2 and
  Referer deleted under every stored key that canonicalises to one of them (net/http copies
  headers under their stored keys, so `Header.Del` misses a lowercase key); net/http keeps them
  for the same hostname on another port and for a subdomain. A redirect replaying a body to
  another authority is refused with a `*RedirectBodyError` unless `AllowOtherHosts`, and a
  replayed body gets `via[0].Trailer`. Error `Location`s and the Engine's `*url.Error` URL keep
  scheme, host and path only: no userinfo, query or fragment. For a caller's own client, set
  `CheckRedirect` to the policy's method before `NewClientEngine`.
- `Chain` places Filters by `Order`, the lower outermost (the `Order*` bands in `filter.go`). Two
  Filters on one order are refused with a `*DuplicateOrderError` unless each is an `OrderSharer`
  reporting true. A Filter added under an existing name replaces it. Nil Filters and empty names
  are kept by `Add` and refused by `Build` as a `*ConfigError`.
- Request-scoped values go through `Attributes` in the context (`WithAttributes`, typed `Key[T]`,
  compared by name). A retrying Filter records the attempt with `WithAttempt` on a context derived
  per attempt.
