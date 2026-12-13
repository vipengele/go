---
name: update-timeout-test-request-counts-race-the-server
kind: gotcha
description: updatetest counts a request only once its handler runs, so a client deadline can end a request the server never counts; read Server.Requests only after shutdown and give requests before a stalled one a seconds-long timeout.
anchors:
  - path: source/update/updatetest/server.go
    blob: a4df1f3aa377
  - path: source/update/github_test.go
    blob: f6bbd23d9dd3
confidence: suspect
---

`updatetest.Server` increments a route's count in its handler before the `Slow` wait, so a 50ms client deadline can cancel a request before any handler reads it: "stalled route requests == 1" is not guaranteed, and a count read right after `Latest` returns can race the handler. `TestGitHubSource_Timeout` (`source/update/github_test.go`) runs the lookup in a nested subtest so the kit server's cleanup (`httptest.Server.Close`) runs before counts are read, asserting the stalled route "at most once", earlier routes once, later ones never. `GitHubSource.Timeout` is per request, so under `-race` a 50ms timeout can expire on a redirect before the stalled request and name the wrong URL; that case uses 2s. The kit's unexported `close` panics on a second call, so a test cannot shut the server down early itself. Recorded from an earlier session; not re-run.
