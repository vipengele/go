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
  constants, and the `-update` flag is registered inside `TestMain`.
- `testdata/*.schema.json` are golden files; `go test -update` rewrites them.
