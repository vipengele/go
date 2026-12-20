---
name: go-work-placeholder-require-is-a-dead-end
kind: dead-end
description: "The ADR-0006 directory replace between siblings is abandoned (ADR-0053): toleo refuses a replace, so a sibling is required at a real tag (v0.0.0 hand-pushed while it has none) and developed through go.work; keep the require because changed-projects reads edges from it."
anchors:
  - path: docs/adr/0053-projects-are-released-by-toleo.md
    blob: 841b94cc551d
  - path: .github/actions/changed-projects/action.yml
    blob: c0bb389dcfb8
confidence: verified
---

ADR-0006 once had dependents carry `replace go.vipengele.org/x => ../x` because a placeholder require of an untagged sibling could not be fetched. ADR-0053 supersedes it (`docs/adr/0053-projects-are-released-by-toleo.md:3-4`): no `replace` between siblings, a sibling is required at one of its tags, `v0.0.0` hand-pushed on `main` while it has none (`:28-33`), and toleo's `release-guardrails` refuse a `replace` in a releasing project (`:41-43`). Keeping the replace and dropping it on a release commit was considered and rejected (`:72-75`). Don't reintroduce a sibling `replace` to get past a fetch error — push the tag instead; details in [[untagged-sibling-require-fails-even-in-workspace-mode]].

Keep the `require` line even where workspace mode would tolerate dropping it: `changed-projects` selects dependents only through go.mod require edges (`.github/actions/changed-projects/action.yml:13-22`), so without the line the dependent is not selected when the sibling changes.
