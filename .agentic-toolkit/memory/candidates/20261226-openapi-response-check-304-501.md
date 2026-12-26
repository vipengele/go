---
about: "httpserver/openapi: a 304 or 501 from a handler must be declared, except a 4xx/5xx problem+json where the matched status has no content or is undeclared"
saw:
  - source/httpserver/openapi/validate.go
---

`(*response).decide` (`validate.go:737-777`): status is looked up exact, then `NXX`, then `default`.
A 400-599 `application/problem+json` passes when that lookup yields no content (`:758`), so an
undeclared 501 passes only as problem+json. A 304 is below 400, so it needs a declared status,
range or default (`:762`). With content declared, a 304 without Content-Type passes (`:768`); with a
Content-Type it must match a declared media type, and `send` refuses a non-empty body (`:870-875`).
Non-JSON matched types are streamed unchecked (`:776`). Response headers other than Content-Type
are not checked (`doc.go:65`).
