---
name: overlay-unknown-key-fails-before-the-allow-list
kind: gotcha
description: A file layer reports an unknown key before it consults the allow-list, so 'not settable in <file>' needs a schema key the allow-list omits, which the greet example cannot produce.
anchors:
  - path: source/config/file.go
    blob: 46d23137f364
  - path: source/examples/greet/app.go
    blob: 61015196d5d6
confidence: verified
---

`fileLoader.pair` looks the key up in the schema first and fails with `unknown key` or `was removed` when
it is absent (`source/config/file.go:311-326`); only a key the schema has reaches `settable`, which fails
with `key %q is not settable in %s` (`:329-331`). greet's configuration has one key and its overlay allows
exactly that key (`WithConfigOverlay` in `source/examples/greet/app.go`), so no greet run can show the
"not settable" error: demonstrating it needs a second schema key left out of the allow-list.
See [[config-overlay-resolves-per-call-and-allow-is-top-level]].
