---
about: "asking whether a member is evaluated in every request, to decide whether unevaluatedProperties judges it, was tried in httpserver/openapi and abandoned"
saw:
  - source/httpserver/openapi/casebody.go
---

The check of the body members a mock case names first collected the schemas that name a member and accepted a
value when any one did, with a yes/no walk over `$ref` and `allOf` deciding whether `unevaluatedProperties`
joined them. Each refinement (every `anyOf` branch, `else`, a `false` branch) left another shape where the
answer was wrong, because "evaluated" depends on which branches accept this value. The same any-one-accepts
rule also refused values a request can hold, such as one that only the second, empty `anyOf` branch takes.

What holds is `namedMember.apply` (`casebody.go`): for each schema, whether it can accept an object holding the
member with this value, evaluated or left over. `and` joins `$ref`, `allOf` and the schema's own keywords, `or`
joins branches. An outcome may claim too much, never too little, so nothing a request can hold is refused.
