---
name: verify-sibling-deps-tag-check-unauthenticated
kind: gotcha
description: verify-sibling-deps lists tags once, anonymously, and a failed listing stops the check; a sibling directory replace is allowed in development mode and, in strict mode, only at a pending or tagged version.
anchors:
  - path: .github/actions/verify-sibling-deps/verify.sh
    blob: 01201a8c8ce2
confidence: verified
---

`.github/actions/verify-sibling-deps/verify.sh` does the work (`action.yml` only calls it). Tags come from ONE unauthenticated `git ls-remote --tags --refs <remote>` (`has_tag`, `verify.sh:26-31`), cached and made only when a verdict needs it. A failed listing (private repo, network) is an `::error::` and `exit 1`, not "no tag" (`:29-31`).

Two modes, read from repo files and tags, never a diff:
- Strict (`:95`): some `docs/release-notes/<project>/v<version>.md` has no tag. A replaced sibling must be required at its pending version (`is_pending`, `:45`: notes exist, tag does not) or a tagged one (`:138`); an unreplaced sibling must be tagged (`:143`).
- Development: a replaced sibling's version is never looked up, so `v0.0.0` passes; an unreplaced one needs its tag.

Both modes accept a replace only when its target resolves, via `realpath -m` (`:116-120`), to `source/<sibling>`, with no version on either side; a pseudo-version require fails (`:134`). See `docs/adr/0006-*` and `docs/adr/0038-*`.
