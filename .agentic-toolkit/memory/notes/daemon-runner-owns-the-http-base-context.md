---
name: daemon-runner-owns-the-http-base-context
kind: invariant
description: The daemon HTTP Runner overwrites srv.BaseContext in Start, so httpserver.New never sets it.
anchors:
  - path: source/daemon/http.go
    blob: fb2f84856fe1
  - path: source/daemon/httpserver/server.go
    blob: 4abba0068f71
confidence: verified
---

`Start` replaces any `srv.BaseContext` with one returning the Runner's base context (`source/daemon/http.go:199`), cancelled after drain. `httpserver.New` therefore leaves it nil (`source/daemon/httpserver/server.go:34`); a caller setting their own on a server passed to `NewHTTPServer` loses it.
