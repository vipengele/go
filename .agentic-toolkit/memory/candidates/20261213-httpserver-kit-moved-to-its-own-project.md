---
about: "the kit's auth.go and server.go, anchored by notes/requireauth-open-paths-must-be-canonical.md and notes/daemon-runner-owns-the-http-base-context.md, are at source/httpserver/"
saw:
  - source/httpserver/builder.go
  - source/httpserver/server.go
  - source/httpserver/auth.go
---

The HTTP server kit is the project `source/httpserver` (module `go.vipengele.org/httpserver`;
`docs/adr/0049-httpserver-is-a-project-of-its-own-and-owns-the-serve-lifecycle-and-health.md:27`).
The files the two notes anchor live under `source/httpserver/`, not `source/daemon/httpserver/`:

- `source/httpserver/auth.go` holds `canonical` and the open-path gate.
- `source/httpserver/builder.go` holds `Builder.Build`, which leaves `BaseContext` nil (doc comment of `Build`).
  The daemon HTTP Runner sets it in `Start` (`source/daemon/http.go`).
- The plain-HTTP warning in `Build` and `CheckListener` is keyed on `TLSConfig`, not on the serve
  method, so a server built with `Builder.TLS` served with `Serve` or `ListenAndServe` is plaintext with no
  warning (`source/httpserver/builder.go`, `Build`, and `source/httpserver/server.go`, `CheckListener`; tracked in vipengele/go#387).
