---
name: daemon-reload-round-rejects-on-load-and-dies-on-reload
kind: rationale
description: In a daemon reload round a failing load rejects the config and Run continues, while any Reload error, panic or overrun is fatal; a deadline test between Reloads cannot use expireReload alone.
anchors:
  - path: source/daemon/supervisor.go
    blob: 53be86de562e
  - path: source/daemon/reload.go
    blob: eb638e05f438
  - path: source/daemon/reload_test.go
    blob: 89655c1d6962
  - path: source/daemon/logging_test.go
    blob: 98cdd1cc1d32
confidence: verified
---

- One round shares one context from `newReloadContext` between `load` and every `Reload` (`reloadRound`, `source/daemon/supervisor.go:622`). A `load` that fails, panics or overruns rejects the config (Warn "reload rejected", no `runner` attr; Run goes on); `loadConfig` (`:671`) recovers a load panic and reports a plain error, not a `*PanicError`, because that type names a Runner. Any `Reload` failing is fatal, like a failed Start.
- `reloadInterrupted` (`:707`) mirrors `interrupted` for Start: a deadline between two Reloads returns `ErrReloadTimeout` naming no Runner while the log record names the Runner not called; a done Run ctx returns nil.
- An abandoned Reload leaves its Runner `running`, so the stop phase may call Stop while Reload still runs (documented on `Reloader`, `reload.go`).
- Test gotcha: expiring the round from inside a Reload that then returns nil races, since the round's select sees the result and `Done()` together. `reload_test.go:493` `expiresOnInspection` cancels on the first `Err()` read instead.
- `checkRecords` (`logging_test.go:84`) requires a `runner` attr on every record, which round records lack, so reload tests filter them. `launchRun` discards logs (`supervisor_test.go:472`); `New` called directly logs to `slog.Default()`.
