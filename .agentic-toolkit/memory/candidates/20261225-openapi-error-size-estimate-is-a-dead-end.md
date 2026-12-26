---
about: "capping an invalid body's errors by an estimate of their size was tried in httpserver/openapi and abandoned"
saw:
  - source/httpserver/openapi/validate.go
  - source/httpserver/openapi/schema.go
---

Charging a fixed number of bytes for each value and level of the body, and refusing to list errors past 64 MiB,
does not bound memory: the real cost also multiplies with what the schema states (anyOf branches, required
names, allOf rules), and the verdict itself holds errors before any estimate applies. Cutting the list to 100
after the library returns has the same fault. What holds is judging each member in a validation of its own
(`lister` in validate.go), so that nothing is held for the whole body but one pointer for each failing child.
