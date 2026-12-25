---
about: "a new reference field on Rejection needs a deep copy in clone(), and new Codes have no exhaustiveness guard"
saw:
  - source/httpserver/rejection.go
  - source/httpserver/errorhandler_test.go
  - source/httpserver/doc.go
---

`Rejection.clone` (`rejection.go:41-45`) copies the struct and deep-copies only `Header`; the
`ErrorHandler` contract (`errorhandler.go:44-46`) promises a handler's changes are seen by no other,
so a slice or map field has to be cloned there too.

No `exhaustive` linter is named in `source/httpserver/.golangci.yml`. The code lists are
hand-kept: `errorhandler_test.go` (`TestBuiltInHandlerWritesTheEnvelopeOfEveryCode`, `TestWireCodes`),
`doc.go:142-146`, `docs/adr/0049-*.md:80-83`.
