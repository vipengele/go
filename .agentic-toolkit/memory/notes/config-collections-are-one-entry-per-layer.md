---
name: config-collections-are-one-entry-per-layer
kind: invariant
description: "A config collection arrives as one Entry holding a Node tree per layer, and map keys must never pass through matchKey, which lowercases and strips - and _."
anchors:
  - path: source/config/bind.go
    blob: 6eaa38b042f9
  - path: source/config/key.go
    blob: a63933209393
  - path: source/config/file.go
    blob: 46d23137f364
  - path: source/config/schema.go
    blob: 69c5d28c1f8d
confidence: verified
---

- A list or map field reaches the binder as one `Entry` whose `Node` is the whole layer's value;
  `binder.bindCollection` (`bind.go:112`) merges on that layer boundary, so splitting a collection into
  one Entry per leaf loses it, and an empty element or map would vanish.
- `matchKey` (`key.go:200`) lowercases and strips `-`/`_` over the whole string, so a map key must not
  reach it: File keeps map keys verbatim (`fileLoader.mapNode`, `file.go:418`) and bind sets them with
  `reflect.Value.Convert` for named string key types (`bind.go:250`).
- Paths have one display form, `profiles[2].env["FOO"]`, through `formatPath`/`parsePath`
  (`key.go:43`, `:68`).
- Collections and their element fields have no env or flag name, so `collide` has nothing to compare
  (`schema.go:440-441`); `Flags` rejects such keys through `collectionAbove` (`flags.go:85`).
