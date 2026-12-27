---
about: "a TokenSource that calls another httpclient.Client with the ctx it is given shares the starting request's Attributes"
saw:
  - source/httpclient/oauth2.go
  - source/httpclient/attributes.go
---

`join` starts `refresh` with `context.WithoutCancel(ctx)` of the starting request (`oauth2.go`), which
keeps its values. `WithAttributes` returns a ctx that already has a set unchanged
(`attributes.go:105-111`), so a nested `Request` send sees marks such as `Idempotent` and overwrites
`Attempts`. A nested client holding the same auth Filter, sending to the bound origin, would join the
flight it is serving and stall until the refresh timeout. Read from the code, not reproduced.
