---
about: "response caps still apply to every status; the terminals.go line pointers have moved"
saw:
  - source/httpclient/terminals.go
  - source/httpclient/client.go
targets: httpclient-caps-every-response-body
verdict: still-true
---

`Response` caps >= 400 at `terminals.go:131-137`; `capped` is `:184-199`, `bodyless` `:282-286`,
`receive` `:156-177`, `statusError` `:216-279`, `cappedBody.Read` `:349-370`; `resolveCap` is
`client.go:143`. The cited test name was not re-checked.
