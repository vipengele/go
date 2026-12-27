---
about: "httpclient still caps every response body, 4xx and 5xx included; some line pointers in the note shifted"
saw:
  - source/httpclient/terminals.go
  - source/httpclient/client.go
targets: httpclient-caps-every-response-body
verdict: still-true
---

`Response` caps a status >= 400 body (`terminals.go:133`), `receive` is at `:156`, `capped` at
`:184`, `statusError` at `:216`, `bodyless` at `:282`, `cappedBody.Read` at `:349`, `resolveCap`
at `client.go:144`.
