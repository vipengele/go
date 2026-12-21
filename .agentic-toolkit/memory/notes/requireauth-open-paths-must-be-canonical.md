---
name: requireauth-open-paths-must-be-canonical
kind: invariant
description: httpserver.RequireAuth skips authentication only for a canonical path (empty RawPath, already clean); matching the cleaned path would let a RawPath-routing router serve a protected route unauthenticated.
anchors:
  - path: source/httpserver/auth.go
    blob: 501e4f32818c
confidence: verified
---

`canonical` (`source/httpserver/auth.go:229-231`) is `u.RawPath == "" && cleanPath(u.Path) == u.Path`, and the open-path match is gated on it (`auth.go:158`). Matching on the cleaned path instead is a bypass: the server accepts any `http.Handler`, and a router that routes on `RawPath` when set (chi) would send `/x%2F..%2Flivez` (Path `/x/../livez`, cleaned `/livez`) to a protected `/{id}` route. `TestRequireAuthEncodedSlashCannotReachAnOpenPath` (`source/httpserver/auth_test.go:218`) pins it.

Side effect (doc comment, `auth.go:135-137`): `RequireAuth` wraps the router, so a non-canonical request without credentials gets 401 before an `http.ServeMux` could redirect it; a probe must request the canonical path.

The kit moved from `source/daemon/httpserver/` to its own project `source/httpserver` (module `go.vipengele.org/httpserver`, ADR-0049).
