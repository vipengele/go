---
about: "slog.SetDefault redirects the log package, so installing a logger can deadlock or drop redaction"
saw: ["source/host/root.go startRoot, source/commons/logging/logging.go FollowsDefault and RedactingWriter"]
---

`slog.SetDefault` points the `log` package at the new handler unless it is slog's initial handler. A
handler chain that ends in slog's initial handler then writes back through `log` and deadlocks on its
mutex. `commons/logging` cannot see inside another package's handler, so a default Host
(`source/host/root.go`) sends `log` through `Logger.RedactingWriter` for a Logger with no
`Writer()` instead of through the slog handler. Restoring the raw `log` output instead loses
redaction. `source/host/root_test.go` covers both the foreign-handler case and the redaction case.
Restoring slog's initial default with `SetDefault` does not undo the redirect: `log.Writer()` and
`log.Flags()` are restored too.
