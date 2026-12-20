---
about: "The group name security_context is a literal in execctx/key.go and in securityctx, since execctx cannot import securityctx, and a logging test pins the two equal"
saw:
  - source/commons/execctx/key.go
  - source/commons/securityctx/securityctx.go
  - source/commons/logging/securityctx_test.go
  - source/commons/logging/execctx.go
---

`execctx.NewKey` refuses `security_context` and any name starting `security_context.`, so a property
cannot collide with the group `securityctx.Attrs` writes (`securityContextKey` in
`source/commons/execctx/key.go`). The name is repeated there because `securityctx` imports
`execctx`, never the reverse; `groupKey` in `source/commons/securityctx/securityctx.go` is the
other copy, and a test in `source/commons/logging/securityctx_test.go` fails when they differ.

The outermost logging handler (`execctxHandler.Handle`, `source/commons/logging/execctx.go`) adds
`execctx.Attrs` only when the context holds an execution context node, and `securityctx.Attrs`
independently of that, both above the redactor, so the principal's attributes are redacted by the
Logger's rules and a nested Logger enriches once.
