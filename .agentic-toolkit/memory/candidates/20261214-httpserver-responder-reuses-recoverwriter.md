---
about: "RequireAuth's respond() wraps the writer in the existing recoverWriter to enforce the UnauthenticatedResponder contract, and the debug log reads the request ID from the request header, because nothing sets the response X-Request-Id in a built server"
saw:
  - source/httpserver/auth.go
  - source/httpserver/middleware.go
---

`respond` in `source/httpserver/auth.go` clones the headers, sets `Cache-Control: no-store` and passes
the responder a `recoverWriter` (`source/httpserver/middleware.go`), which already records status,
write, flush and hijack and keeps `FlushError`, `Hijack` and `Unwrap`. A `false` with `written`
unset restores the cloned headers and raises the 401; a `false` after a write is logged and kept.
A responder panic is not caught there: it reaches `Recover`. A 1xx other than 101 does not set
`written`, so a `false` after a 103 restores headers the client has already seen. The debug log
line reads `X-Request-Id` from the request, as `ProblemDetails` does; `Recover` reads the response
header, which nothing outside `RequireAuth` sets.
