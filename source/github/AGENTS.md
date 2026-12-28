# github

`go.vipengele.org/github`: a client for GitHub's REST API, built on `httpclient`. ADR-0101 holds its
rules (two client types, the wait a rate limit decides, what a write is sent again after) and
ADR-0085 the token and ETag rules. Read `doc.go` first. It requires `commons`, `resilience` and
`httpclient`, each required at a tag and developed through the root `go.work` (ADR-0053).
The package `app` holds GitHub App authentication and imports `github` and `internal/rest`.

## Commands (run from `source/github`)

```bash
go build ./...
go vet ./...
go test -race -shuffle=on ./...
gofmt -l .
golangci-lint run
```

## Gotchas

- `ReadClient` and `Client` share methods by embedding: a method that reads goes on `reads` and sends
  through `rest.Client.Read`, one that writes goes on `writes` and sends through `rest.Client.Write`.
  The choice is by effect, not HTTP method, and decides what is sent again after a failure.
- `depguard` in `.golangci.yml` allows the standard library and the packages it names, each ending in
  `$`: an entry without it matches by prefix, so `go.vipengele.org/github` would admit
  `go.vipengele.org/github/app`. A new package, of this module or a sibling, needs its own entry.
  A second rule denies `github/app` to every file outside `source/github/app`, and `deps_test.go`
  fails when `github` depends on it.
- The Installation's OAuth2 Filter is outside the retry Filter: all attempts of a call carry one token,
  and an error of the token exchange is not retried by the call. The `rest.Bearer` Filter is inside it:
  each attempt asks for the secret, so an App's JWT is signed after a rate-limit wait, not before.
- The client that exchanges for an installation token never waits on a rate limit and never carries the
  Installation's Filter, which would wait on itself.
- The exchange runs on the context of the request that started it, with that caller's
  `httpclient.Attributes` hidden.
- `app`'s token source keeps the error of an exchange that fails in the last five minutes of the last
  token, until the rate limit ends or for 30 seconds, never past the token's expiry: `httpclient.OAuth2`
  keeps none, and would exchange again, and wait for it, at every call. No other error is kept.
- An exchange that begins in those five minutes, one that a 401 forces included, is bounded at ten
  seconds, since every call waits for it though the token held still works. Any other has two minutes.
- `.toleo.yaml` excludes the project from releases, so no tag is cut for it.
