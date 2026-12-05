# jsonschema

`go.vipengele.org/jsonschema`: turns a Go type into the JSON Schema (draft 2020-12) of the JSON that
`encoding/json` writes for it, byte-stable, so a consumer can commit the schema and fail its tests
when the file is stale. Read `doc.go` first. It requires no sibling and no module: the standard
library only (`docs/adr/0044-a-json-schema-is-generated-from-go-types-by-jsonschema.md`).

## Commands (run from `source/jsonschema`)

```bash
go build ./...
go vet ./...
go test -race -shuffle=on ./...
gofmt -l .
golangci-lint run
go mod tidy
```

## Gotchas

- `depguard` in `.golangci.yml` allows the standard library and this module, nothing else. The
  conformance validator is a test file, since a validator library is not allowed.
- `gochecknoglobals` rejects any package-level `var`, test files included: tables are functions or
  constants, and the golden switch is the environment variable `JSONSCHEMA_UPDATE`, read by `updating()`.
- `testdata/*.schema.json` are golden files; `JSONSCHEMA_UPDATE=1 go test ./...` rewrites them. The
  `schematest` subpackage (golden assertions for a consumer's tests) reads the same variable;
  `golden_test.go` cannot use it, since `schematest` imports this package, so it keeps its own code.
- A type with a marshaler needs `Schemer` and a string type with an Enum source needs no marshaler;
  `known.go` holds the table of the four standard-library types, matched by exact type, as a
  function since a table variable would be a global.
- A test type that implements `JSONSchemaEnum` or `JSONSchema` is picked up by every generated
  schema that reaches it, so a fixture type is named for what it models and not reused for another
  shape.
