---
name: config-load-builds-schema-with-empty-env-prefix
kind: rationale
description: config.Load builds its Schema with an empty env prefix because the Env provider derives variable names from its own prefix, so a custom provider cannot rely on the Schema's prefix.
anchors:
  - path: source/config/config.go
    blob: 030eaf6782b2
  - path: source/config/env.go
    blob: b6d7b1cf81be
confidence: verified
---

`Load` calls `NewSchema(defaults, "")` (`source/config/config.go:98`; `seed.go:48` does the same). `Env(prefix, lookup)` stores the prefix on the provider and derives each name with `envName(p.prefix, f.key)` (`source/config/env.go:29-51`), so the Schema's prefix only feeds `Field.Env()` and the collision check. A shared prefix cannot create or remove a collision between two names, which is why the empty one is safe; threading a prefix through `Load` needs that revisited. Variables are looked up per known field, never scanned (ADR-0012, `docs/adr/0012-configuration-is-a-provider-based-project.md`).
