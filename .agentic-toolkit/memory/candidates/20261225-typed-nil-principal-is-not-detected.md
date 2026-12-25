---
about: "securityctx.Validate refuses a nil Principal but not a nil pointer inside one, on purpose"
saw:
  - source/commons/securityctx/principal.go
  - source/httpserver/auth.go
---

`Validate` (`source/commons/securityctx/principal.go`) compares the interface with `nil` only. A typed
nil pointer an application returns as its Principal passes that check, and `p.ID()` then panics when the
method dereferences its receiver.

This is deliberate: such a Principal is a broken implementation, as one whose `ID()` changes is
(ADR-0066), so no reflect check or recover guards against it. Nobody gets in: `RequireAuth`
(`source/httpserver/auth.go`) calls `securityctx.Establish` before the handler, and `Recover` answers
500 in a server the Builder makes. A chain assembled by hand without `Recover` leaves the panic to
net/http.
