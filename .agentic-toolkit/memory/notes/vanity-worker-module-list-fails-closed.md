---
name: vanity-worker-module-list-fails-closed
kind: invariant
description: The vanity Worker reads modules.json from R2 with a 60s per-isolate cache and fails closed (503 unreadable, 404 unknown), so a newly published project can 404 for about a minute.
anchors:
  - path: tools/vanity-worker/src/modules-source.ts
    blob: 78ba182574ae
  - path: tools/vanity-worker/src/index.ts
    blob: 128f5174402e
  - path: tools/vanity-worker/wrangler.toml
    blob: b8f2f53a5f1d
confidence: verified
---

The module list is not generated at build time: `wrangler.toml:13` binds the R2 bucket as `MODULE_LIST`, the object key is `modules.json` (`src/modules-source.ts:4`), and `.github/workflows/publish-vanity-modules.yml` writes it from every `source/**/go.mod` on main. `readModuleList` (`modules-source.ts:24`) validates it; an absent object, read error, non-JSON or schema rejection all become `ModuleListUnavailableError`.

The cache TTL is `MODULE_LIST_TTL_MS = 60_000` (`modules-source.ts:11`), per isolate. A go-get request answers 503 when the list cannot be read (`src/index.ts:81`) and 404 for an unknown module (`:86`); the doc comment at `:54-55` gives the reason, that a 404 would tell the Go command a served module does not exist. There is deliberately no bundled fallback or stale-if-error.

Consequence: a project whose go.mod has merged resolves only after `publish-vanity-modules` ran and each isolate's cache expired, up to about 60s later. This is why release's `verify` waits on the Worker, see [[release-tag-pushed-only-after-verify]].
