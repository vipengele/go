---
about: "httpserver/openapi: a 304 or 501 from a handler must be declared, except a 4xx/5xx problem+json where the matched status has no content or is undeclared"
saw:
  - source/httpserver/openapi/validate.go
---

`(*response).decide` (`validate.go`) looks the status up through `declaredFor`: exact, then `NXX`, then
`default`. A 400-599 `application/problem+json` passes when that lookup yields no content, so an
undeclared 501 passes only as problem+json. A 304 is below 400, so it needs a declared status, range or
default. With content declared, a 304 without Content-Type passes; with a Content-Type it must match a
declared media type, and `(*response).send` refuses a non-empty body. Non-JSON matched types are streamed
unchecked. Response headers other than Content-Type are not checked (the package comment, `doc.go`).
