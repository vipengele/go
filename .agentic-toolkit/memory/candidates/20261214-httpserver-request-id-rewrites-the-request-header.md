---
about: "The requestID middleware overwrites the request's X-Request-Id with the kept or generated ID, because ProblemDetails and RequireAuth's debug log read that request header directly"
saw:
  - source/httpserver/requestid.go
  - source/httpserver/problem.go
  - source/httpserver/auth.go
---

`requestID()` in `source/httpserver/requestid.go` keeps an inbound `X-Request-Id` only when it is
one value of 1 to 128 characters from `[A-Za-z0-9._-]`, otherwise generates 32 hex digits, and
sets the result on the request header as well as the response header and the context
(`RequestID(ctx)`). `ProblemDetails` (`source/httpserver/problem.go`) and the debug log of
`RequireAuth` (`source/httpserver/auth.go`) read `r.Header.Get("X-Request-Id")`, so without the
overwrite they would carry a malformed client value. Moving them to `RequestID(r.Context())`
would make the overwrite unnecessary.

`Recover` clears every response header but `X-Request-Id` before its 500, so the CORS headers
`cors` set are lost on a panic's 500 and a cross-origin page cannot read it
(`source/httpserver/middleware.go`, `Recover`).
