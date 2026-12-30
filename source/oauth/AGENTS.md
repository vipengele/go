# oauth

`go.vipengele.org/oauth`: the sign-in of a native app through the person's browser, the OAuth 2.0
authorization code grant with PKCE on a loopback port (RFC 8252). Read `doc.go` first. It requires
`httpclient` and `commons`, each at a tag and developed through the root `go.work` (ADR-0053).

## Commands (run from `source/oauth`)

```bash
go build ./...
go vet ./...
go test -race -shuffle=on ./...
gofmt -l .
golangci-lint run
go mod tidy
```

## Structure

- `oauth.go` — `Config`, `New`, the options and `Tokens`.
- `signin.go` — `Client.SignIn`: the listener, the page that leads to it, the authorization request and
  the exchange of the code.
- `callback.go` — `callbackHandler`, all that the listener answers.
- `endpoint.go` — `Refresh`, `Revoke` and `post`, the one place that sends a request.
- `source.go` — `Source`, the `httpclient.TokenSource` over a refresh token.
- `errors.go` — the package's errors, and `fixedCause`, which stands in for an error of the transport.

## Rules

- No token, code, verifier, state, sign-in link or client secret reaches an error, a log record or a process
  argument. The errors of `net/http`, `net/url` and `encoding/json` can quote a request or a response,
  so none is wrapped: `post` uses `fixedCause` or a constant text. An error code from outside passes
  through `tokenErrorCode` or `authorizationErrorCode`.
- The client secret is an option, never a field of `Config` (`docs/THREAT_MODEL.md`).
- The function that opens the browser gets the file URL of a page, neither the link to the listener nor
  the authorization URL: what it gets ends up in the arguments of a process, which other accounts can
  read, and whoever uses the link or the authorization URL first can complete the sign-in with an account
  of their own. The link is only in the page, a 0600 file in a 0700 directory that `SignIn` removes. That
  the link works once is no substitute: it does not stop a first user who is quicker than the browser.
- A request without the state never ends the sign-in, or any web page could end it. There is no check
  of the `Host` header, since a request counts only when it knows the state or the link.
- The listener is ended with `Close`, not `Shutdown`, which waits for connections a browser opened
  ahead of need. `end` therefore flushes the page before it hands over the result.
- `requestTokens` returns the new refresh token of an answer that is unusable otherwise, and `Source`
  keeps it before it looks at the error: a provider that replaces refresh tokens has ended the old
  one.
- `Source` holds `slot` from the reading of the refresh token to the end of the callbacks. `Stop`
  waits for the slot, so it also waits for the storing of a new refresh token.
- The package starts no unit of work: a sign-in and a renewal are steps of the operation of their
  caller.

## Tests

- `provider_test.go` — the fake authorization server, which checks the verifier against the challenge
  and quotes secrets in its refusals, and `checkClean`, which holds secrets out of an error and all it
  wraps.
- The tests replace the process's default loggers and look at every goroutine, so none runs in
  parallel.
