---
about: "a companion whose exit error holds a *host.PanicError anywhere is isolated under PanicIsolate instead of stopping the Host, so UseReload ends the Host after a panicked Reload through a second companion, reload-halt"
saw:
  - source/daemon/usereload.go
  - source/host/engine.go
---

A member's `Reload` that panics, or returns an error holding a `*host.PanicError`, is fatal under
either panic policy. Returned as the exit of the "reload" companion, the Host takes it for a panic of
that companion and `host.PanicIsolate` keeps running. The "reload-halt" companion
(source/daemon/usereload.go) watches the exit of "reload" and stops the Host.
