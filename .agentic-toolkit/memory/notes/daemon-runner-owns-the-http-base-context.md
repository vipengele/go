---
name: daemon-runner-owns-the-http-base-context
kind: invariant
description: httpserver.Start/StartListener (which the daemon HTTP Runner calls) overwrite srv.BaseContext, so Builder.Build leaves it nil and a caller's own BaseContext is lost.
anchors:
  - path: source/httpserver/serve.go
    blob: e9af6f101db5
  - path: source/httpserver/builder.go
    blob: 6dff94ff99ee
  - path: source/daemon/http.go
    blob: ffdca24bd14c
confidence: verified
---

`serve` replaces any `srv.BaseContext` with one returning a base context detached from ctx's cancellation and security context (`source/httpserver/serve.go:176-178`), cancelled only after Stop's drain (doc comment `serve.go:113-118`). The daemon HTTP Runner's `Start` reaches it through `httpserver.Start`/`StartListener` (`source/daemon/http.go:183-188`). `Builder.Build` therefore leaves `BaseContext` nil (`source/httpserver/builder.go:385`); a caller setting their own on a server passed to `NewHTTPServer` or `httpserver.Start` loses it, and a server must not be passed to a second Start while running (`serve.go:136-138`).

The kit moved from `source/daemon/httpserver/` to the project `source/httpserver` (ADR-0049).
