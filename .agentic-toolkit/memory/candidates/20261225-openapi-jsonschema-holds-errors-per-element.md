---
about: "santhosh-tekuri/jsonschema holds an error for every failing element and every anyOf branch, for a verdict alone too, so httpserver/openapi has it judge one member at a time"
saw:
  - source/httpserver/openapi/schema.go
  - source/httpserver/openapi/validate.go
---

The library collects the errors of a whole value before it returns, each with a copy of its location, and in
its boolean mode it still visits every array element and keeps an error for each branch of an anyOf that
refuses it. A 1 MiB body against a 100-variant union took 1.75 GB for the verdict alone.

- `prepare` (schema.go) wraps the schema of each member and element in `judgeOf`, which leaves one small error.
- `lister` (validate.go) lists errors by validating each member on its own through a schema extension.
- `TestWhatIsHeldForAnInvalidBody` bounds the live heap; `TestEveryKeywordWithSchemasIsKnown` fails when a
  library upgrade adds a keyword with schemas that `replaceMembers` does not know.
