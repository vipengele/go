---
about: "a require of an untagged sibling fails the build only once a package of it is imported; the bare require line alone builds, so it does not prove the tag exists"
saw:
  - source/httpserver/go.mod
  - go.work
---

With `go.work` listing `source/host` and no `source/host/v0.0.0` tag, adding only
`require go.vipengele.org/host v0.0.0` to `source/httpserver/go.mod` left `go build ./...` in
`source/httpserver` passing. Once a file imported `go.vipengele.org/host`, the build of `httpserver`,
`httpserver/telemetry`, `daemon` and `host` itself failed with
`unknown revision source/host/v0.0.0`. Refines `untagged-sibling-require-fails-even-in-workspace-mode`.
