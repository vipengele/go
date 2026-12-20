---
name: redaction-flush-runs-on-the-runs-own-goroutine
kind: gotcha
description: cli/core flushes the redacting log writer (redaction.Writer) from the run's own goroutine, never when ExecuteArgs returns, because a run abandoned on a second interrupt keeps writing.
anchors:
  - path: source/cli/core/execute.go
    blob: 4b3d81172331
  - path: source/cli/core/app.go
    blob: f1304e62ad58
  - path: source/commons/redaction/writer.go
    blob: 16409d25d45b
confidence: verified
---

`App.ExecuteArgs` passes the flush (`logFlags.flush`) as `ended` to `executeArgsEnded` (`source/cli/core/app.go:283-284`), and `runThenEnd` defers it around `cobra.Run` on the goroutine that runs the command (`source/cli/core/execute.go:291-300`; doc comment `execute.go:239-243`). A `defer flush()` in `ExecuteArgs` is wrong: after a second interrupt `executeArgsEnded` returns `ExitInterrupted` (`execute.go:278-279`) while the abandoned run still writes, and a mid-run `redaction.Writer.Flush` (`source/commons/redaction/writer.go:155`) emits half a header name (`Author`), so the rest (`ization: secret`) arrives later and matches nothing. `TestAbandonedRunIsFlushedWhenItEnds` (`source/cli/core/logging_test.go:594`) pins it.

Cost: an abandoned run's last unterminated line is flushed when that run ends, possibly after `ExecuteArgs` returned; if the process exits first, the line is lost. `Writer.Close` only flushes and leaves the destination open (`writer.go:161-164`), so the installed default logger keeps writing through the writer.
