# httpserver/openapi

Module `go.vipengele.org/httpserver/openapi`, directory `source/httpserver/openapi`, tag
`source/httpserver/openapi/vX.Y.Z`: a project nested inside `httpserver` (ADR-0060), whose module
leaves this directory out. It serves the operations of OpenAPI 3.1 documents through `httpserver`
and refuses everything else (ADR-0067).

It requires `go.vipengele.org/httpserver` and `go.vipengele.org/commons` at their tags, built against
their directories through `go.work`; neither requires it, so `httpserver` stays free of the OpenAPI
libraries.

## Commands

Run from `source/httpserver/openapi`: `go build ./...`, `go vet ./...`,
`go test -race -shuffle=on ./...`, `golangci-lint run`.

## Layout

- `doc.go` — the package documentation.
- `document.go` — `load` reads the JSON documents, checks them and lists their operations; the
  exported `Problem`, its kinds and `ProblemsError`.
- `match.go` — path templates and the `matcher`, whose `match` alone decides which operation a request
  has. What skips authentication and what serves the request both ask it.
- `schema.go` — `compile` builds the `checker` of each operation, compiling every schema once, in place
  within its document; which formats are asserted.
- `params.go` — the effective parameters, the supported styles and how a value converts to its type.
- `validate.go` — `checker.request` and `checker.response` check what comes in and what goes out; a
  refused response sends nothing.
- `security.go` — the security in effect for an operation: open, or alternatives of scopes.

## Gotchas

- `.golangci.yml` enables `depguard` in strict mode, `gochecknoglobals` and `forbidigo`: a new
  import outside the allow list or a package-level variable fails lint. Test files may also import
  `commons/execctx` and `commons/clock`.
- Only this module depends on the OpenAPI libraries, `github.com/getkin/kin-openapi` and
  `github.com/santhosh-tekuri/jsonschema/v6`.
