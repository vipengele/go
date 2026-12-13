---
name: pflag-1-1-invalid-int-message-is-pinned
kind: gotcha
description: cli/core usage-error tests pin pflag v1.1.0's 'must be an integer' wording, so a pflag bump that changes parse-error text fails execute_test.go first.
anchors:
  - path: source/cli/core/go.mod
    blob: 0dca89673d3c
  - path: source/cli/core/execute_test.go
    blob: 140617d36935
confidence: verified
---

`source/cli/core/go.mod:7` requires `github.com/spf13/pflag v1.1.0`. With it an invalid int flag value
renders `invalid argument "many" for "--times" flag: must be an integer` (earlier pflag appended the
`strconv.ParseInt` text). `source/cli/core/execute_test.go:186`, `:257` and `:2090` assert that exact
stderr, so a pflag bump that changes parse-error wording fails there, and a merge of such a bump into a
branch that edits those tables needs the expectation carried over.
