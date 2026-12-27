---
about: "with redirects unfollowed, Do and Text succeed on a 302 because only status 400 and above is an error"
saw:
  - source/httpclient/terminals.go
  - source/httpclient/engine.go
---

`RedirectPolicy` has no follow-nothing setting (`MaxRedirects <= 0` means 10, `redirect.go`); a rule
returning `http.ErrUseLastResponse` does it, through `NewEngineWithRedirects` or a `NewClientEngine`
client's `CheckRedirect` (`engine.go`). `receive` (`terminals.go`) errors only for 101 and >= 400, so
`Do` returns nil on the 302 (probe confirmed). `Request.Response` is the way to read `Location`.
