---
about: "http.ErrNotSupported from a flush means to httpserver that nothing was sent, which the openapi writer does not hold to"
saw:
  - source/httpserver/middleware.go
  - source/httpserver/openapi/validate.go
---

`mayHaveFlushed` (`source/httpserver/middleware.go`) takes a flush error matching
`http.ErrNotSupported` as proof that nothing of the response was sent; `Handler`, `Recover` and
`RequireAuth` then still answer the error, and `Log` records no status.

`response.FlushError` (`source/httpserver/openapi/validate.go`) sends the status before it flushes the
writer below, so under one that cannot flush, such as `http.TimeoutHandler`'s, an `httpserver.Handler`
or `Recover` inside a `Raw` operation writes its error envelope into the body of the 200.

Dead end: having `FlushError` return an error that does not match `http.ErrNotSupported`. A handler
that goes on writing when flushing is unsupported then stops, and the client gets a truncated 200.
Telling both apart needs an error that matches and also says that the response has begun.
