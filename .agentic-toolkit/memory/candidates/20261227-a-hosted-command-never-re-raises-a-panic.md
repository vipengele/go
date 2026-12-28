---
about: "A command run as a host Task panics on the goroutine of its member: the stack cli/core writes for a run with Interrupts never appears beside the one of host.PanicError"
saw:
  - source/cli/core/host.go
  - source/cli/core/execute.go
---

`App.hostedEnv` sets `Interrupts` to nil (`source/cli/core/host.go`), so `executeArgsEnded` runs a
hosted command inline (`source/cli/core/execute.go`). Its panic reaches the Host with every frame, and
`App.Report` writes that stack once, from `host.PanicError` (`writeStacks`).

Only `Execute`, `App.Execute` and an `ExecuteArgs` whose caller sets `Interrupts` run the command on a
goroutine of its own. There the panic is raised again on the caller's goroutine, so `executeArgsEnded`
writes the stack of the run to `env.Stderr` first.
