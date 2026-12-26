---
about: "the shared error is ai.Error in ai/core, which prints only a cause marked by the exported ai.Printable; the anthropic adapter's invalid() marks nothing, so its positions are still read from Err"
saw:
  - source/ai/core/error.go
  - source/ai/anthropic/request.go
  - source/ai/conversational/core/validate.go
targets: ai-error-text-drops-adapter-causes
verdict: now-false
---

`(*Error).Error` (`source/ai/core/error.go`) prints the first cause in `Err`'s tree that `ai.Printable`
marked. `Request.Validate` (`source/ai/conversational/core/validate.go`) marks its causes; `invalid` in
`source/ai/anthropic/request.go` wraps a plain error, so "message 2 content 1: ..." is absent from the
printed text. The note's conclusion holds, but `invalidError` and `source/ai/conversational/core/error.go`
do not exist.
