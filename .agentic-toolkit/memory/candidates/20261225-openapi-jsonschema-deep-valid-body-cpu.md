---
about: "a valid body nested thousands of levels costs jsonschema up to 39 s for 1 MiB, which is why httpserver/openapi bounds the nesting of a request body"
saw:
  - source/httpserver/openapi/validate.go
---

The library appends to the slice of the location for each element. Where that slice is exactly full, every
append copies the whole location, so the CPU time is the number of elements times their depth: 515k numbers at
depth 8,705 of a recursive schema took 36 to 39 s, with nothing wrong in the body. `maxDepth` (100, checked in
`checkBody` before anything else) keeps the worst case under a second. A JSON
response with a schema has a higher bound of its own, `maxResponseDepth` (1000, checked in `response.send`).
