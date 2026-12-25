---
about: "a new reference field on Rejection needs a deep copy in clone(), and new Codes have no exhaustiveness guard"
saw:
  - source/httpserver/rejection.go
  - source/httpserver/errorhandler_test.go
  - source/httpserver/doc.go
---

`Rejection.clone` (`rejection.go`) copies the struct and deep-copies only `Header` and `Errors`; the
`ErrorHandler` contract (`errorhandler.go`) promises a handler's changes are seen by no other,
so any further slice or map field has to be cloned there too.

No `exhaustive` linter is named in `source/httpserver/.golangci.yml`. The code lists are
hand-kept: `errorhandler_test.go` (`TestBuiltInHandlerWritesTheEnvelopeOfEveryCode`, `TestWireCodes`),
`doc.go`, `docs/adr/0049-*.md:80-83`.
