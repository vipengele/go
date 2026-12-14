---
about: "httpserver's Handler and Recover clear the headers a failed handler set before rejecting, a Rejection's Err is logged by its own Status and not the answered one, and a request path starting with a backslash reaches handlers percent-escaped"
saw:
  - source/httpserver/handler.go
  - source/httpserver/middleware.go
  - source/httpserver/rejection.go
---

`Handler` snapshots `w.Header()` before calling the function and, when it returns an error with
nothing written, restores that snapshot before `Reject`, so a `Set-Cookie` or `Content-Encoding`
the function set never reaches the error response while headers outer middleware set
(`SecureHeaders`, `X-Request-Id`) stay (`source/httpserver/handler.go`, `Handler`). `Recover` does
the same on a panic but keeps only `X-Request-Id`, so a nosniff header `SecureHeaders` set is
cleared there and only the built-in and problem-details handlers set it again
(`source/httpserver/middleware.go`, `Recover`).

`logServerCause` logs a returned `*Rejection`'s `Err` when its own `Status` is 5xx or outside
200–599, whatever status an `ErrorHandler` then answers with; `Reject` itself never logs `Err`
(`source/httpserver/handler.go`, `source/httpserver/rejection.go`,
`TestHandlerLogsTheCauseByTheRejectionStatusNotTheAnsweredOne`).

`url.URL.RequestURI` escapes a backslash, so the `/\` guard in the session redirect example never
sees a path beginning `/\`; the redirect stays safe because `next` carries the escaped form
(`TestSessionRedirectsANavigationalGetToTheLoginPage` in `source/httpserver/auth_test.go`).
