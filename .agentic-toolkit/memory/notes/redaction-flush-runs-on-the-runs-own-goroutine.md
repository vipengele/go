---
name: redaction-flush-runs-on-the-runs-own-goroutine
kind: gotcha
description: cli/core flushes the redacting log writer from the run's own goroutine, never when ExecuteArgs returns, because a run abandoned on a second interrupt keeps writing.
anchors:
  - path: source/cli/core/execute.go
    blob: 079951bfbbeb
confidence: verified
---

`App.ExecuteArgs` passes the flush as `ended` to `executeArgsEnded`, and `runThenEnd` defers it around `cobra.Run` on the goroutine that runs the command (`source/cli/core/execute.go:235-285`). A `defer flush()` in `ExecuteArgs` is wrong: after a second interrupt `executeArgsCtx` returns while the abandoned run still writes, and a mid-run `RedactingWriter.Flush` emits half a header name (`Author`), so the rest (`ization: secret`) arrives later and matches nothing. `TestAbandonedRunIsFlushedWhenItEnds` (`logging_test.go:558`) pins it.

Cost: an abandoned run's last unterminated line is flushed when that run ends, possibly after `ExecuteArgs` returned; if the process exits first, the line is lost. Closing the writer instead was rejected because it would silence the process-wide `slog.Default` after every normal run.
