---
about: "nothing tells whether work goes on after Host.Run returns, so code that runs after it cannot flush a shared redacting writer safely"
saw:
  - "having App.Report write the unfinished line of the UseLogging logger"
---

A dead end, tried in three forms: flushing the shared `redaction.Writer` once `Host.Run` has returned, unless work
may still write to it.

- The error of `Run` does not tell: a Stop called once the grace period is spent, of a member that had already
  exited, is not waited for and is no `ErrStopTimeout` (`stopMember` in `source/host/engine.go`).
- A count of the Starts, Stops and open `Done` channels does not tell either: `httpserver` closes `Done` after a drain
  that was cut short while handlers run on (`source/httpserver/serve.go`), and a reload round leaves its load or Reload
  behind (`source/daemon/reload.go`).

A flush in the middle of a line splits a secret, and the rest matches no rule (`Flush` in
`source/commons/redaction/writer.go`). `App.Report` (`source/cli/core/host.go`) therefore flushes nothing. Under a Host each call of
`LogWriterFrom` (`source/cli/core/logging.go`) returns a writer of its own instead, which the owner of the stream closes.
