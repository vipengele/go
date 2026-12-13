---
name: greet-example-versions-come-from-go-mod
kind: gotcha
description: The greet example's tests read sibling versions from its go.mod because under go.work the test binary's build info reports (devel) for every sibling.
anchors:
  - path: source/examples/greet/guide_test.go
    blob: 8d81248ba05c
  - path: source/examples/greet/go.mod
    blob: "587492595020"
  - path: go.work
    blob: 0d3ab1b758a9
confidence: verified
---

`source/examples/greet` is in the workspace (`go.work:19`) and its `go.mod` has no `replace`. With the
workspace active each sibling resolves from the working tree, so `debug.ReadBuildInfo()` reports
`(devel)` and a version check built on build info fails although `go.mod` is correct. `requiredVersions`
therefore parses `go.mod` with `modfile.Parse` (`guide_test.go:239-262`, rationale at `:235-238`).

The same function fails the test on any `replace` in the example's `go.mod` (`guide_test.go:250-253`),
since the example must require releases.
