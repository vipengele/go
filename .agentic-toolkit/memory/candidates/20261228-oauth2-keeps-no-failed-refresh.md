---
about: "httpclient.OAuth2 remembers no failed refresh: while a held token is due but unexpired, every request asks the TokenSource again and waits for it, so a slow source has to keep its own failure"
saw:
  - source/httpclient/oauth2.go
  - source/github/app/installation.go
---

- When a refresh fails and the stored token is unexpired, `oauth2Auth` sends the stored token
  (`source/httpclient/oauth2.go`, the branch after `flight.err`), and nothing records the failure. The
  next request starts another refresh and waits for it before it sends the same stored token.
- `tokenSource.keep` (`source/github/app/installation.go`) holds the error for that window only: the
  last token is due and unexpired. A failure kept with no such token would refuse requests that a new
  exchange could serve, and one kept past the token's expiry would do so for as long as `RetryAt` says.
- The refresh timeout can drop a token the source already returned, so what a source remembers of its
  last answer is not proof that OAuth2 saved it.
