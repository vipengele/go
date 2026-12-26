---
about: "one reload round, reloadRound in reload.go, is run by UseReload; the rule that a failing load rejects and a failing Reload is fatal still holds"
saw:
  - source/daemon/reload.go
  - source/daemon/usereload.go
targets: daemon-reload-round-rejects-on-load-and-dies-on-reload
verdict: still-true
---

The round is `reloadRound.run`, with `load`, `interrupted` and `failed` beside it (source/daemon/reload.go).
`reloadCompanion.round` (source/daemon/usereload.go) only builds its targets. The functions the note calls `loadConfig` and
`reloadInterrupted` are `reloadRound.load` and `reloadRound.interrupted`.
