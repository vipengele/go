---
about: "per-route auth can live in the handler behind Build without changing httpserver's chain"
saw:
  - source/httpserver/builder.go
  - source/httpserver/auth.go
  - source/httpserver/middleware.go
  - source/httpserver/configurer.go
---

`RequireAuth` is exported and finds the error chain and logger in the request context
(`auth.go`, `errorChainFrom`), so it can wrap single routes inside the handler given to `New`, with
no `Builder.Authenticator`. `LimitBody` is `http.MaxBytesHandler`: it wraps the body and reads and
refuses nothing, so auth done behind it still precedes any body read.

What is lost that way: `Binding` is only reachable through `Builder.Authenticator`, so an
authenticator factory's error handlers and open paths are not registered; `canonical` is
unexported; a `ServeMux` inside the handler redirects non-canonical paths and writes its own
plain-text 404/405, neither going through `Reject` or preceded by auth unless the router does it.
`UnauthenticatedPaths` matches exact paths or prefixes only, with no method or path template
(`auth.go`, `matchesAny`).

A handler that implements `ServerConfigurer` (`configurer.go`) needs none of that to open single
requests: its `Unauthenticated` predicate decides per request while the server keeps its own
`Builder.Authenticator`, and its `ErrorHandlers` join the chain.
