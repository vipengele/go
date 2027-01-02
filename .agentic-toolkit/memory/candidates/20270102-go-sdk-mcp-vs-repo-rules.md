---
about: "go-sdk v1.9.1 has no MCP tasks support and takes a plain *slog.Logger, which libraries here may not hold"
saw:
  - docs/adr/0051-libraries-take-only-a-redacting-logger-from-commons-logging.md
  - source/commons/logging/logging.go
---

In the module cache, `github.com/modelcontextprotocol/go-sdk@v1.9.1`:
`grep -rnE '"tasks/|modelcontextprotocol/tasks' --include=*.go .` has no hits, so the tasks
extension is the server's to add (`mcp.AddReceivingCustomMethod`, `mcp/server.go:2601`;
capability `Extensions`, `mcp/protocol.go:2364`). Not checked: newer SDK versions, and whether a
custom method can carry what the extension needs (a task result in answer to `tools/call`).
`ServerOptions.Logger` and `StreamableHTTPOptions.Logger` are `*slog.Logger`
(`mcp/server.go:97`, `mcp/streamable.go:175`). `commons/logging.Logger` exports `Handler()`
(`logging.go:162`), so `slog.New(l.Handler())` is the candidate bridge, untested.
