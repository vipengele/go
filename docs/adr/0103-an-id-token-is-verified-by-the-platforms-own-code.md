# An ID token is verified by the platform's own code, and a refusal says whether it is a 403 or a 503

Status: accepted. It amends the authenticator clause of
`0084-the-http-server-kit-has-a-fixed-middleware-order-and-pluggable-auth.md`.

A Go server has to admit the callers whose Google ID token names an allowed address.
`go.vipengele.org/idtoken` verifies the token itself, on the standard library, and fetches Google's
keys through `httpclient`. It accepts one signature algorithm (RS256) from one provider, so the
parts of a general OpenID Connect verifier that choose algorithms and providers are risk it does not
need.

A valid token of another account, and keys that cannot be fetched, are not the same answer as a bad
token. So `httpserver`'s `RequireAuth` answers an authenticator's error that reports
`Forbidden() bool` as true with a 403, one that reports `Unavailable() bool` as true with a 503, and
any other with the 401. The methods keep an authenticator free of any import of `httpserver`.

## Considered options

- **`github.com/coreos/go-oidc`.** Audited and widely used, but it brings `go-jose` and `x/oauth2`,
  fetches outside `httpclient`, takes a token with several audiences, and reports a failed key fetch
  only as text.
- **The authenticator writing its own 403 through `UnauthenticatedResponder`.** The response skips the
  application's error handlers.
- **401 for every refusal.** A person signed in to the wrong account, or an outage of Google, looks
  to a client like a bad token.
