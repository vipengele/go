---
about: "with redirects unfollowed, Do and Text succeed on a 302 because only status 400 and above is an error"
saw:
  - source/httpclient/terminals.go
  - source/httpclient/engine.go
---

`RedirectPolicy` has no follow-nothing setting (`MaxRedirects <= 0` means 10, `redirect.go:128-131`);
refusing all redirects takes `NewClientEngine` with `CheckRedirect` returning `http.ErrUseLastResponse`
(`engine.go:25-40`). `receive` (`terminals.go:156-177`) errors only for 101 and >= 400, so `Do` returns
nil on the 302 (probe confirmed). `Request.Response` is the way to read `Location`.
