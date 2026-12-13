---
name: release-pr-needs-dependent-require-at-sibling-pending-version
kind: gotcha
description: "A release PR for a dependent project needs its go.mod require bumped to the sibling's pending version, not just release notes: strict mode accepts a replaced sibling only at a pending or tagged version."
anchors:
  - path: .github/actions/verify-sibling-deps/verify.sh
    blob: 01201a8c8ce2
confidence: verified
---

With release notes present the project is in strict mode (`verify.sh:96`). A sibling replaced by its
directory is then accepted only when `source/<sibling>/<version>` is tagged or
`docs/release-notes/<sibling>/<version>.md` exists (`verify.sh:136-140`), and every non-replaced sibling must
be tagged (`:141-147`). In development mode (no notes) the replaced sibling's required version is never
looked up (`:127-130`). So a notes-only follow-up PR works only if the dependent's `require` already names
the sibling's pending or tagged version; a placeholder such as `v0.0.0` fails, and a stale tagged version
passes the check but builds the release commit against the old API.
Release flow itself: ADR-0037 and ADR-0038.
