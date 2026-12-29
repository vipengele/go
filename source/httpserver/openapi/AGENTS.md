# httpserver/openapi

Module `go.vipengele.org/httpserver/openapi`, directory `source/httpserver/openapi`, tag
`source/httpserver/openapi/vX.Y.Z`: a project nested inside `httpserver` (ADR-0060), whose module
leaves this directory out. It serves the operations of OpenAPI 3.1 documents through `httpserver`
and refuses everything else (ADR-0067). The application decides who may run what (ADR-0097).

It requires `go.vipengele.org/httpserver` and `go.vipengele.org/commons` at their tags, built against
their directories through `go.work`; neither requires it, so `httpserver` stays free of the OpenAPI
libraries.

## Commands

Run from `source/httpserver/openapi`: `go build ./...`, `go vet ./...`,
`go test -race -shuffle=on ./...`, `golangci-lint run`.

## Layout

- `doc.go` — the package documentation.
- `api.go` — `API`: what registers handlers, and `ConfigureServer`, which loads, compiles and checks
  everything for one server and lists every problem at once.
- `operation.go` — `Operation`, `Request` and `Response`: how a typed or raw handler reads the checked
  request and writes its response, and the `Declaration` with the examples it is given.
- `handler.go` — `server`, what one built server serves: the order of the checks of a request, the
  question to the `Authorizer`, and the predicate that opens requests.
- `document.go` — `load` reads the JSON documents, checks them and lists their operations; `inspect`
  refuses every null that is not a literal value, so later code needs no nil check of the model; the
  exported `Problem`, its kinds (two of the mock cases' are in `casefile.go` and `casebody.go`) and
  `ProblemsError`.
- `bounds.go` — the request schemas that do not bound a string, an array or the names of an object. It walks
  the documents as written, and `ConfigureServer` lists what it finds unless `AllowUnboundedSchemas` is called.
- `match.go` — path templates and the `matcher`, whose `match` alone decides which operation a request
  has. What skips authentication and what serves the request both ask it.
- `schema.go` — `compile` builds the `checker` of each operation, compiling every schema once, in place
  within its document, and prepares the compiled schemas so that judging a value holds little; which
  formats are asserted.
- `judge.go` — the `judge`, which holds what is remembered while one body is checked: the verdict of each
  schema on each object and array, and the digests that `uniqueItems` compares. It works on copies of the
  compiled schemas, which concurrent requests share, and is pooled with them. `judges.refusal` gives the first
  thing wrong with a request value.
- `body.go` — the limit on how long a request body takes to arrive, and the 408. It moves the read and
  write deadlines of the connection at the first read of the body.
- `params.go` — the effective parameters, the supported styles and how a text is read as the value the
  schema accepts; the rule is in `testdata/contract/README.md`.
- `validate.go` — `checker.request` and `checker.response` check what comes in and what goes out; a
  refused response sends nothing.
- `security.go` — `Authorizer`, which the application implements to decide who may run a secured operation,
  and the security in effect for an operation. The server itself gives schemes and scopes no meaning.
- `casefile.go` — `readCases` reads the YAML files of mock cases (ADR-0098) into cases that hold their
  file and line, and lists every problem of form. Values stay as written. A value reached through aliases
  is converted once and shared between cases, so never mutate it.
- `cases.go` — `LoadCases` and `Cases`: checks each case against its operation. Parameters are read by
  `parameter.read` and responses written through `checker.response`, the code that serves, so the check at
  start and the one while serving cannot disagree. Keep one code path for both. Its `comparer` matches a
  request with the cases by the `judge`'s digests.
- `casebody.go` — the check of the body members a request case names: whether a compiled schema names
  each member, at every depth, and whether the schemas together can accept its value. An error there may
  miss an impossible value, never refuse one a request can hold.
- `mock.go` — `Answer`, which picks the function or the fitting case, the 501 and the ETag with its 304;
  `Func`, which must not be called while serving; `WithoutGeneral`. Concurrent requests share the cases, so
  `Answer` returns copies. `validate.go`'s `declaredFor` finds a declared response for the response check,
  the check of a case and the ETag.
- `contract_test.go` and `testdata/contract/` — the contract as JSON cases, and the runner that serves
  them. A TypeScript server runs the same files, so nothing in them is specific to Go; the format is
  in `testdata/contract/README.md`.

## Gotchas

- `.golangci.yml` enables `depguard` in strict mode, `gochecknoglobals` and `forbidigo`: a new
  import outside the allow list or a package-level variable fails lint. Test files may also import
  `commons/logging/logtest`, `commons/execctx` and `commons/clock`.
- `server.route` alone decides what a request is for. The predicate and `serve` both call it: a second
  way to decide opens a secured operation.
- A compiled schema is not the library's own: `prepare` wraps the schema of each member and element so
  that its errors hold no location, and judges `propertyNames` itself. Judge a request with `judges.refusal`
  and list the errors of a response with `check`: the work of both is linear in the value.
  `judgeOf(schema).Validate` remembers nothing, so on a body its work can double with each level. Reading the error of
  `schema.Validate` misplaces it and holds memory in proportion to the body. A keyword that applies a
  schema to a member or an element belongs in `replaceMembers`, one that applies it to the value itself in
  `replaceInPlace` or `judge.copyOf`.
- The library judges every keyword of a schema beside the one that fails. `judge.copyOf` splits a schema into
  an `allOf` whose stages it judges in turn, those whose work does not grow with the value first: a keyword
  put in an earlier stage than its cost allows makes a refused request expensive.
- `maxDepth` and `maxResponseDepth` guard the stack, since the library recurses: without them a small
  deep body holds hundreds of megabytes, or overflows the stack and ends the process.
- What a server serves lives in the `HandlerConfig` that `ConfigureServer` returns, never on the `API`,
  which can be built more than once.
- Nothing logged quotes a request or response value. The text of an `encoding/json` error can, and
  so can `UnmarshalTypeError.Field`, which holds map keys: of a request body the handler's type cannot
  hold, only Go types and the byte offset are logged.
- A handler gets the value the schema judged: a request body that repeats a name is refused, and a
  typed body is decoded with the case of its names. A plain `json.Unmarshal` of a body ignores case
  and lets a member the schema did not judge fill a field.
- Only this module depends on the OpenAPI libraries, `github.com/getkin/kin-openapi` and
  `github.com/santhosh-tekuri/jsonschema/v6`. It also requires `go.yaml.in/yaml/v4` directly, to read the
  files of mock cases.
