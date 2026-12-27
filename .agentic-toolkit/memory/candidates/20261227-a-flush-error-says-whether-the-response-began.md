---
about: "a flush error matching http.ErrNotSupported means to httpserver that nothing was sent, unless it has a ResponseBegun method"
saw:
  - source/httpserver/middleware.go
  - source/httpserver/openapi/validate.go
---

`mayHaveFlushed` (`source/httpserver/middleware.go`) takes a flush error matching
`http.ErrNotSupported` as proof that nothing of the response was sent, so `Handler`, `Recover` and
`RequireAuth` still answer their error and `Log` records no status. An error in whose chain
`errors.As` finds a `ResponseBegun() bool` method that returns true says the opposite.

A writer that sends the status before the writer below it refuses the flush has to return such an
error. `response.FlushError` (`source/httpserver/openapi/validate.go`) does, with `begunError`; without
it a `Handler` inside a `Raw` operation behind `http.TimeoutHandler` writes its error envelope into the
body of the 200. No exported identifier states the contract: the method name is the link between the
two modules.

Dead end: returning an error that does not match `http.ErrNotSupported`. A handler that goes on
writing when flushing is unsupported then stops, and the client gets a truncated 200.
