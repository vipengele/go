---
name: config-yaml-node-accepts-duplicate-keys
kind: gotcha
description: "Decoding into a yaml.Node accepts a repeated mapping key, so the config file provider tracks seen keys itself under matchKey; dotted a.b and nested a: {b:} are the same key."
anchors:
  - path: source/config/file.go
    blob: 46d23137f364
confidence: verified
---

The yaml decoder does not reject duplicate keys when it fills a `yaml.Node`, so `scope` keeps `seen` (`source/config/file.go:242`) keyed by `matchKey(key)` and fails the later spelling, quoting the first one's spelling and line (`file.go:334-339`). Only field keys are checked; group mappings may repeat and merge. A second YAML document is an error (`file.go:200`), a merge key `<<` is an unknown key (`file.go:114`), and an explicit null (`key:`) is an error rather than "no value" (`file.go:355`, `isNull` at `:577`).
