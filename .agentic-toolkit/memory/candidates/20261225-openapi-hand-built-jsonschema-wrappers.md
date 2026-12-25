---
about: "a jsonschema.Schema built by hand around a compiled one needs a Location and must not reach a dynamic reference"
saw:
  - source/httpserver/openapi/schema.go
---

`judgeOf` (schema.go) wraps a compiled schema in a literal `jsonschema.Schema`. The library slices the location
of a schema by the length of the one around it when it reports a cycle, so an empty Location between two
compiled schemas panics. It also reads the unexported `resource` field, which only its compiler sets, of every
enclosing schema for `$recursiveRef` and `$dynamicRef`. No document with either loads: `TestRecursiveRefIsRefused`
and `TestDynamicRef` hold that.
