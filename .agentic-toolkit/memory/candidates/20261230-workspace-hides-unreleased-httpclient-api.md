---
about: "a new project can compile against a sibling's unreleased API, and only GOWORK=off shows it"
saw:
  - "httpclient.NewEngineWithRedirects built in the workspace for source/oauth and was missing from the required tag v0.4.0"
---
`go.work` builds every project against its siblings' checkouts, so a new project that calls an API
no tag carries passes the workspace build. `source/httpclient/engine.go` has
`NewEngineWithRedirects`, which the tag `source/httpclient/v0.4.0` does not carry, and
`source/oauth/oauth.go` builds its transport with `httpclient.NewClientEngine` instead. Build a new
project with `GOWORK=off` to prove it against the versions its `go.mod` requires.
