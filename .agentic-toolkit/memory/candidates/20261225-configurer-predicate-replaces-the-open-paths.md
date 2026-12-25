---
about: "a ServerConfigurer's Unauthenticated predicate replaces both UnauthenticatedPaths lists and skips the canonical-path rule"
saw:
  - source/httpserver/configurer.go
  - source/httpserver/builder.go
  - source/httpserver/auth.go
---

`Build` (`builder.go`) passes `requireAuth` (`auth.go`) one decision: the handler's predicate when it
is non-nil, and otherwise `openPaths` over the Builder's and the Binding's paths. The two are never
combined, so a listed path cannot open an operation the handler secures, and a path an authenticator
opens through its `Binding` answers 401 on such a server.

The canonical-path rule lives inside `openPaths`, so it does not cover the predicate: the handler
answers for itself, and a predicate that matches differently from its routing opens a secured route.
