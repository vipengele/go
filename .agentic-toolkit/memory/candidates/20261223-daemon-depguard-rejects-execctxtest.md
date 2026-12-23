---
about: "daemon's depguard allow list does not admit commons/execctx/execctxtest in tests"
saw:
  - "Daemon tests that need the static root call execctx.Start in a child process"
---

`source/daemon/.golangci.yml` lists the imports daemon's tests may use and `commons/execctx/execctxtest`
is not among them, so `source/daemon/root_test.go` starts the root with `execctx.Start` in a child
process. Add the package to the allow list before using the kit in daemon.
