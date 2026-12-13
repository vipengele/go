---
name: validate-uses-byte-loops-not-regexp-globals
kind: rationale
description: commons enables gochecknoglobals, so validate checks rules with byte loops and keeps ErrEmpty and ErrInvalid as its only package-level variables; a precompiled regexp would be flagged.
anchors:
  - path: source/commons/.golangci.yml
    blob: 3896d0517e24
  - path: source/commons/validate/validate.go
    blob: 6a0567944115
confidence: verified
---

`source/commons/.golangci.yml:5` enables `gochecknoglobals`, which exempts `Err`-prefixed sentinels and flags any other package-level variable, a `regexp.MustCompile` included. `validate` therefore loops over bytes (`Slug` at `validate.go:61`, `PathSegment` at `:160`) and declares only `ErrEmpty` (`:26`) and `ErrInvalid` (`:30`). Reaching for a package-level regexp when adding a rule fails lint, not a test. Other projects' `.golangci.yml` enable the same linter. Whether it also lints test files was not verified.

`PathSegment` requires a lowercase letter or digit first, so `spec.Identity.DirName` needs no leading-dot check of its own; one would be unreachable.
