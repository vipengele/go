---
about: "httpserver.Authenticator is satisfiable by a project that requires only commons, and only its UnauthenticatedResponder can make RequireAuth answer 403 without an error handler"
saw:
  - source/httpserver/auth.go
  - source/httpserver/openapi/handler.go
---

`Authenticator` (`source/httpserver/auth.go`) is `Authenticate(*http.Request) (securityctx.Principal, error)`
and `Challenge() string`, so it is met structurally without importing `httpserver` (and its `host`,
`config`, yaml graph). `requireAuth` turns every Authenticate error into a 401 Rejection; the error type
is not inspected. A 403 comes from `RespondUnauthenticated` writing the response itself and returning
true (no Rejection, no challenge header), from an error handler, or from the `openapi` Authorizer
(`source/httpserver/openapi/handler.go`, `authorize`), which needs the caller authenticated first.
