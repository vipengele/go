---
about: "http.ErrNotSupported from a flush means to httpserver that nothing was sent"
saw:
  - source/httpserver/middleware.go
  - source/httpserver/openapi/validate.go
---

`mayHaveFlushed` (`source/httpserver/middleware.go`) takes a flush error matching
`http.ErrNotSupported` as proof that nothing of the response was sent; `Handler`, `Recover` and
`RequireAuth` then still answer the error, and `Log` records no status.

A writer that sends the status before it flushes the writer below, as `response.FlushError`
(`source/httpserver/openapi/validate.go`) does, therefore must not pass that error on:
`http.TimeoutHandler`'s writer supports no flush, so the error envelope would land in the body of the
200. The same holds for `WriteHeader`: record state after the outer call returns, since net/http panics
on an invalid status with nothing sent.
