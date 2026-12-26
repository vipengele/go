# Mock answers are part of the openapi package

Status: accepted. It adds to `0067-an-openapi-document-drives-an-http-server.md`.

A program can serve mock answers for an OpenAPI document from files of **Mock case**s. `LoadCases` reads
and checks them, and the handler it leads to is given to `CatchAll`. It is part of the package
`httpserver/openapi`, not a package or project of its own, because a case is only useful when the check
at start and the check while serving agree: the same code finds the operation, reads a parameter and
judges a response. A program that loads no cases links none of this code, and the YAML library is one the
module's OpenAPI library already brings.

Only the Go module has it. The contract that Go and TypeScript share (ADR-0067) is what a server accepts
and refuses, and a mock answer is a handler like any other.

## Considered options

- **A package `openapi/mock` in the same module.** The checks are unexported, so they would have to be
  published for this one user or moved under `internal/`.
- **A nested project.** The same, as an API between two modules. A nested project keeps a dependency away
  from those who do not need it (ADR-0060), and there is none to keep away.
- **Wrapping an existing mock server.** Hoverfly brings about 45 modules, has an open vulnerability report
  without a fixed version and needs one written answer for each combination of states. WireMock needs Java.
- **Serving the document's examples.** They are documentation, and one example cannot answer differently
  for each value asked for.
