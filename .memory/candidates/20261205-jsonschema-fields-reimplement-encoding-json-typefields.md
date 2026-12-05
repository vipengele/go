---
about: "jsonschema fields.go reimplements encoding/json's typeFields because the stdlib exports no field list; the differential test in fields_test.go is what keeps it faithful"
saw:
  - source/jsonschema/fields.go
  - source/jsonschema/fields_test.go
  - source/jsonschema/.golangci.yml
---

`source/jsonschema/fields.go` (`structFields`) copies the algorithm of `encoding/json`'s unexported
`typeFields`: breadth-first walk of embedded structs, dominance by depth then tagged-ness, an
ambiguous name dropped, result sorted by index sequence. The standard library exports no way to list
the properties it writes, so a Go release that changes `typeFields` is caught only by
`TestEmbeddingFollowsEncodingJSON` and `TestEmbeddedPointerWritesAllItsFieldsOrNone` in
`source/jsonschema/fields_test.go`, which marshal real values and compare the written keys.

`source/jsonschema/.golangci.yml` enables `gochecknoglobals`, so test files hold no package-level
`var`: `source/jsonschema/main_test.go` registers `-update` inside `TestMain` and golden tests read it
with `flag.Lookup`.
