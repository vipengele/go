---
about: "cli/core flushes the redacting log writer (redaction.Writer) from the run's own goroutine, never when ExecuteArgs returns, because a run abandoned on a second interrupt keeps writing"
saw:
  - source/cli/core/execute.go
  - source/commons/redaction/writer.go
  - source/cli/core/logging_test.go
---

`App.ExecuteArgs` passes the flush as `ended` to `executeArgsEnded`, and `runThenEnd` defers it
around `cobra.Run` on the goroutine that runs the command (`source/cli/core/execute.go`). A
`defer flush()` in `ExecuteArgs` is wrong: after a second interrupt `executeArgsCtx` returns while
the abandoned run still writes, and a mid-run `redaction.Writer.Flush` (`writer.go:131`) emits half a
header name (`Author`), so the rest (`ization: secret`) arrives later and matches nothing.
`TestAbandonedRunIsFlushedWhenItEnds` (`source/cli/core/logging_test.go:577`) pins it.

Cost: an abandoned run's last unterminated line is flushed when that run ends, possibly after
`ExecuteArgs` returned; if the process exits first, the line is lost. The run flushes its pending
bytes when it ends; `Writer.Close` only flushes and leaves the destination open
(`source/commons/redaction/writer.go:140-142`), so the installed default logger keeps writing
through the writer.
