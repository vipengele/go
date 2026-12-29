---
about: "httpclient.OAuth2 remembers no failed refresh: while a held token is due but unexpired, every request starts another refresh beside itself and none sees it fail, so a source that must not be asked each time has to keep its own failure"
saw:
  - source/httpclient/oauth2.go
  - source/github/app/installation.go
---

- A request that finds a due but unexpired token is sent with it at once (`tokenOnce`,
  `source/httpclient/oauth2.go`). When the refresh beside it fails, nothing records the failure, and the
  next request starts another. A request waits for a refresh, and gets its error, only when no token is
  held or the one held has expired or was rejected by a 401.
- `tokenSource.keep` (`source/github/app/installation.go`) holds the error for that window only: the
  last token is due and unexpired. A failure kept with no such token would refuse requests that a new
  exchange could serve, and one kept past the token's expiry would do so for as long as `RetryAt` says.
- A 401 during that time asks the source too, so the request fails with the kept error.
- The refresh timeout can drop a token the source already returned, so what a source remembers of its
  last answer is not proof that OAuth2 saved it.
