---
name: jsonschema-fields-reimplement-encoding-json-typefields
kind: rationale
description: jsonschema's structFields copies encoding/json's unexported typeFields because the stdlib exports no field list, and only the differential tests in fields_test.go catch a Go release that changes it.
anchors:
  - path: source/jsonschema/fields.go
    blob: 8ac27e926acf
  - path: source/jsonschema/fields_test.go
    blob: 51f8cbce3590
confidence: verified
---

`structFields` (`source/jsonschema/fields.go:34`) follows `encoding/json`'s `typeFields` (breadth-first walk of
embedded structs, dominance by depth then tagged-ness, ambiguous names dropped). The standard library exports no
way to list the properties it writes, so drift is caught only by `TestEmbeddingFollowsEncodingJSON`
(`source/jsonschema/fields_test.go:240`) and `TestEmbeddedPointerWritesAllItsFieldsOrNone` (`:313`), which marshal
real values and compare written keys. When a Go upgrade breaks them, fix `structFields`, not the tests.
