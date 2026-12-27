---
about: "the OAuth2 Filter's refresh runs beside the request that started it, so it must share no mutable request state"
saw:
  - source/httpclient/oauth2.go
  - source/httpclient/oauth2_test.go
  - source/httpclient/token.go
---

A request whose stored token is due but unexpired and not rejected starts or joins the refresh and is sent at once (`tokenOnce`, `source/httpclient/oauth2.go`). Three consequences:

- **Attributes.** The refresh context keeps the request's values, but `join` gives it a fresh `*Attributes`: `WithAttributes` shares one set per context, so a retrying Client under the `TokenSource` would record its attempts and circuit state as the API request's. Pinned by `TestOAuth2RefreshKeepsTheContextsValuesButNotItsAttributes`.
- **Process exit.** The Filter has no way to wait for a refresh, so a short-lived program can exit between a rotating source's token call and the Save. `TokenSource`'s doc comment puts the wait on the program (`source/httpclient/token.go`).
- **Tests.** A test that sends inside the margin runs in a `synctest` bubble and calls `synctest.Wait` before it counts token calls or expects the new token: the refresh outlives `RoundTrip`.
