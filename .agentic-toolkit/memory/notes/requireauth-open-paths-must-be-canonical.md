---
name: requireauth-open-paths-must-be-canonical
kind: invariant
description: httpserver.RequireAuth skips authentication only for a canonical path (empty RawPath, already clean); matching the cleaned path would let a RawPath-routing router serve a protected route unauthenticated.
anchors:
  - path: source/daemon/httpserver/auth.go
    blob: 45a7eb37d072
confidence: verified
---

`canonical` (`source/daemon/httpserver/auth.go:98-99`) is `u.RawPath == "" && cleanPath(u.Path) == u.Path`, and the open-path match is gated on it (`:82`). Matching on the cleaned path instead is a bypass: `New` accepts any `http.Handler`, and a router that routes on `RawPath` when set (chi) would send `/x%2F..%2Flivez` (Path `/x/../livez`, cleaned `/livez`) to a protected `/{id}` route. `TestRequireAuthEncodedSlashCannotReachAnOpenPath` in `auth_test.go` pins it.

Side effect (`auth.go:76-77`): `RequireAuth` wraps the router, so a non-canonical request without credentials gets 401 before an `http.ServeMux` could redirect it; a probe must request the canonical path.
