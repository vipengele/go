---
about: "a companion whose exit error holds a *host.PanicError anywhere is isolated under PanicIsolate instead of stopping the Host, so an error passed on from a member must be converted first"
saw:
  - source/daemon/usereload.go
  - source/host/engine.go
---

A member's `Reload` may return an error that holds a `*host.PanicError`, for example from a Group it
runs. Returned as the exit of the reload companion, the Host takes it for a panic of the companion,
and `host.PanicIsolate` keeps running with a member whose reload failed. `withoutHostPanic`
(source/daemon/usereload.go) rebuilds it as a `*daemon.PanicError` naming the member, which stops the
Host under either policy.
