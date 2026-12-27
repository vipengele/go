---
about: "the OAuth2 Filter's refresh runs beside the request that started it, so what it shares with that request is seen from two sides"
saw:
  - source/httpclient/oauth2.go
  - source/httpclient/oauth2_test.go
  - source/httpclient/token.go
---

A request whose stored token is due but unexpired and not rejected starts or joins the refresh and is sent at once (`tokenOnce`, `source/httpclient/oauth2.go`). Three consequences:

- **Attributes.** The refresh context keeps the request's values, but `join` gives it a fresh `*Attributes`: `WithAttributes` shares one set per context, so a retrying Client under the `TokenSource` would record its attempts and circuit state as the API request's. An `httptrace.ClientTrace` in the context does see both exchanges; the `OAuth2` doc comment says so. Pinned by `TestOAuth2RefreshKeepsTheContextsValuesButNotItsAttributes`.
- **Process exit.** The Filter has no way to wait for a refresh, so a short-lived program can exit during a rotating source's token call and lose the new refresh token. Watching for a running call is not enough, in the store (`Save` comes after the call succeeded, `obtain`) or in the source (the refresh goroutine may not have reached it yet). `TokenSource`'s doc comment therefore asks a rotating source for a way to stop it (`source/httpclient/token.go`).
- **Tests.** A test that sends inside the margin runs in a `synctest` bubble and calls `synctest.Wait` before it counts token calls or expects the new token: the refresh outlives `RoundTrip`. A test that a token is not refreshed counts token calls, because the header sent is the same either way.
