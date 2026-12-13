---
about: "notes/requireauth-open-paths-must-be-canonical.md and notes/daemon-runner-owns-the-http-base-context.md cite source/daemon/httpserver/, which is now source/httpserver/"
saw:
  - source/httpserver/server.go
  - source/httpserver/auth.go
---

The HTTP server kit is the project `source/httpserver` (module `go.vipengele.org/httpserver`), no
longer a package of `daemon` (`docs/adr/0049-httpserver-is-a-project-of-its-own-and-owns-the-serve-lifecycle-and-health.md:27`).
The files the two notes anchor moved with their history and unchanged logic:

- `source/daemon/httpserver/auth.go` is `source/httpserver/auth.go`; `canonical` and the open-path
  gate are as the note describes.
- `source/daemon/httpserver/server.go` is `source/httpserver/server.go`; `New` still leaves
  `BaseContext` nil (`source/httpserver/server.go`, doc comment of `New`), and the daemon HTTP
  Runner still replaces it in `Start` (`source/daemon/http.go`).
- The plain-HTTP warning in `New` and `CheckListener` is keyed on `TLSConfig`, not on the serve
  method, so a `WithTLS` server served with `Serve` or `ListenAndServe` is plaintext with no
  warning (`source/httpserver/server.go`, `New` and `CheckListener`; tracked in vipengele/go#387).
