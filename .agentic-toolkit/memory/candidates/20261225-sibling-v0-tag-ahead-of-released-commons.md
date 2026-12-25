---
about: "a project requiring a sibling's v0.0.0 tag cannot be tidied or built with GOWORK=off while that tag uses commons code no release carries; go mod tidy -e writes the right go.mod"
saw:
  - source/httpserver/go.mod
  - source/host/go.mod
---

`source/host/v0.0.0` was tagged on `main` while `host` used `commons` code newer than the `commons`
version its `go.mod` requires (`source/host/go.mod`). In `source/httpserver`, which requires both,
`go mod tidy` then fails: the tests of `host` import `commons/execctx/execctxtest`, which
`commons v0.6.0` does not contain. `GOWORK=off go build ./...` fails as well. `go mod tidy -e` still
writes a complete `go.mod` and `go.sum`, and the workspace build passes.
