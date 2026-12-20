---
name: forbidigo-needs-analyze-types-for-aliased-context
kind: gotcha
description: "Every .golangci.yml that forbids context.Background/TODO also sets forbidigo analyze-types: true, reportedly because without it an aliased import (c.TODO()) passes; don't drop it as redundant."
anchors:
  - path: source/*/.golangci.yml
    matches:
      - path: source/commons/.golangci.yml
        blob: e49a3acb4f9d
      - path: source/config/.golangci.yml
        blob: 79ee5feb21bf
      - path: source/daemon/.golangci.yml
        blob: c0c71ec82274
      - path: source/filelock/.golangci.yml
        blob: fc80fbbd0495
      - path: source/filestore/.golangci.yml
        blob: 9269551df211
      - path: source/httpclient/.golangci.yml
        blob: 6d8b52fcab11
      - path: source/httpserver/.golangci.yml
        blob: 875dbb410524
      - path: source/jsonschema/.golangci.yml
        blob: a37251989b36
      - path: source/postgres/.golangci.yml
        blob: 987025754d96
      - path: source/resilience/.golangci.yml
        blob: 6991148a8b15
      - path: source/update/.golangci.yml
        blob: d3ed79459da6
  - path: source/*/*/.golangci.yml
    matches:
      - path: source/ai/anthropic/.golangci.yml
        blob: 56616390856c
      - path: source/cli/core/.golangci.yml
        blob: a5b76773b176
      - path: source/cli/spec/.golangci.yml
        blob: be39e03fe881
      - path: source/cli/state/.golangci.yml
        blob: 79ee5feb21bf
      - path: source/daemon/telemetry/.golangci.yml
        blob: 5c70b1daabae
      - path: source/examples/greet/.golangci.yml
        blob: 1faf55e6fdee
      - path: source/httpserver/telemetry/.golangci.yml
        blob: b3e494ad51e1
      - path: source/jobs/core/.golangci.yml
        blob: 5eacbed5dfdc
      - path: source/postgres/telemetry/.golangci.yml
        blob: b7186f8d8ef3
      - path: source/telemetry/core/.golangci.yml
        blob: 19e3ec2a4980
confidence: suspect
---

Each project that enables forbidigo forbids `^context\.(Background|TODO)$` and sets `linters.settings.forbidigo.analyze-types: true` next to it (`source/commons/.golangci.yml:18-22`; the same pair is in every `source/*/.golangci.yml` and in nine nested `source/*/*/.golangci.yml`). Nothing in the files says why. The explorer reported that without `analyze-types` an aliased import (`c "context"; c.TODO()`) passes with no finding; the curator did not re-run that, so treat the reason as unverified.

Not every project uses forbidigo: `source/ai/anthropic/.golangci.yml` enables neither the linter nor the pattern. Test-kit paths are excluded per project (`^logging/(logging\.go|logtest/)` in commons, `commons/.golangci.yml:14-16`). Where a public seam takes no context, the call site carries `//nolint:forbidigo // <reason>` (e.g. `source/cli/core/execute.go:193`, `app.go:282`).
