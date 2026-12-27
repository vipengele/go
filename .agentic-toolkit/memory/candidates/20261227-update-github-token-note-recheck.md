---
about: "update still keeps its GitHub token to the API host through a derived client"
saw:
  - source/update/githubauth.go
targets: update-github-token-stays-on-the-api-host
verdict: still-true
---

Read `githubauth.go`: `apiClient` copies the client, `tokenTransport` adds Authorization only for the
API host, `CheckRedirect` returns `*CrossHostRedirectError`. The `download.go:278` pointer and the
ETag cache `State` claim were not re-checked.
