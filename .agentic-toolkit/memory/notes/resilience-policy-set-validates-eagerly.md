---
name: resilience-policy-set-validates-eagerly
kind: gotcha
description: resilience.Get[C] is a package function because methods cannot be generic, so a call without an override must spell Get[RetryConfig](s, name), and NewPolicySet builds every knowable resolution so Pipeline cannot fail on configuration.
anchors:
  - path: source/resilience/policyset.go
    blob: 7b277b0c4a80
  - path: source/resilience/config.go
    blob: 2951d5267a24
confidence: verified
---

- `Get[C Config]` (`source/resilience/policyset.go:170`) is a function, not a method; the kind comes from `kindOf[C]()`
  (`source/resilience/config.go:21`), inferred from an override or written out as in the doc example at
  `policyset.go:167`.
- `NewPolicySet` (`policyset.go:102`) builds and discards the built-in plus kind layers under the empty name
  (`:128`) and each configured name's kinds (`:133-143`), so a configuration error surfaces at construction; only
  an override can fail later, at `Get`.
