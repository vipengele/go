---
about: "RequireAuth still opens only canonical paths; pointers in the note moved"
saw:
  - source/httpserver/auth.go
targets: requireauth-open-paths-must-be-canonical
verdict: still-true
---

`openPaths` returns `canonical(r.URL) && matchesAny(...)` (`source/httpserver/auth.go:165`) and
`canonical` is at `auth.go:245` (note body says 231-233 and 160).
`TestRequireAuthEncodedSlashCannotReachAnOpenPath` is still at `auth_test.go:218`.
