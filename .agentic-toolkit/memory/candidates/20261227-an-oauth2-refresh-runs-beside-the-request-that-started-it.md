---
about: "the OAuth2 Filter's refresh runs beside the request that started it, so what it shares with that request is seen from two sides"
saw:
  - source/httpclient/oauth2.go
  - source/httpclient/oauth2_test.go
  - source/httpclient/token.go
---

A request whose stored token is due but unexpired and not rejected starts or joins the refresh and is sent at once (`tokenOnce`, `source/httpclient/oauth2.go`). Three consequences:

- **Attributes.** The refresh context keeps the request's values, but `join` gives it a fresh `*Attributes`: `WithAttributes` shares one set per context, so a retrying Client under the `TokenSource` would record its attempts and circuit state as the API request's. An `httptrace.ClientTrace` in the context does see both exchanges; the `OAuth2` doc comment says so. Pinned by `TestOAuth2RefreshKeepsTheContextsValuesButNotItsAttributes`.
- **Process exit.** The Filter has no way to wait for a refresh, so a short-lived program can exit during a rotating source's token call and lose the new refresh token. Only the source knows when a call runs: `Save` comes after it succeeded (`obtain`). `TokenSource`'s doc comment says so (`source/httpclient/token.go`).
- **Tests.** A test that sends inside the margin runs in a `synctest` bubble and calls `synctest.Wait` before it counts token calls or expects the new token: the refresh outlives `RoundTrip`.
