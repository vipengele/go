---
name: release-tool-key-must-be-git-excluded
kind: gotcha
description: release-tool.yml appends the minisign key path to .git/info/exclude before writing it, because an untracked key makes GoReleaser refuse a real release as a dirty tree.
anchors:
  - path: .github/workflows/release-tool.yml
    blob: a139b3e3d74f
confidence: verified
---

The step at `.github/workflows/release-tool.yml:206-208` appends `/<repo-relative key path>` to `git rev-parse --git-path info/exclude` before the key file exists (comment at `:191-192`). GoReleaser's git validation counts an untracked file as a dirty tree; `--snapshot` or `--skip=validate` skips that check, which is why the workflow runs on the real tag in both modes: a snapshot-based self-test would pass while every real release failed (ADR-0089). The key must resolve inside the workspace, otherwise the step errors (`:198-203`).
