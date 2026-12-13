---
name: wget-unescapes-quote-against-updatetest-routes
kind: gotcha
description: updatetest routes on the exact EscapedPath, so a wget test with a quote in an asset name 404s first; shell tests with a quote use curl.
anchors:
  - path: source/update/updatetest/server.go
    blob: a4df1f3aa377
  - path: source/update/installscript/render.go
    blob: c1c3ff87f476
confidence: suspect
---

`source/update/installscript/render.go:128` builds the asset URL with `url.PathEscape`, so `'` is sent as
`%27`. `source/update/updatetest/server.go:370` looks the route up by `r.URL.EscapedPath()`. An earlier
session observed that GNU wget rewrites `%27` to a literal `'` before sending, so the lookup misses, the
server logs "updatetest: unexpected request", and wget's retry with the original escaping succeeds; curl
sends the path as given. The wget behaviour was not re-run here (the code pointers were).
