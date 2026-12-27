---
about: "the httpclient retry Filter must not read a body it discards, nor let a classifier read a 101: bounding those reads with a context was tried and left a hang each time"
saw:
  - source/httpclient/retry.go
  - source/httpclient/policyfilter.go
  - source/httpclient/timeout.go
---

`discard` (`policyfilter.go`) closes unread and `RetryOutcome.Body` (`retry.go`) returns nothing for a
101. Tried and reverted: tying a 101's body to the attempt's context with `closeWhenDone`. A
`TimeoutFilter` inside the retry Filter derives its deadline below that context, so its expiry closed
nothing. A bounded `io.CopyN` before the close hung too: `attempt` has detached the policy's context
by then, so a stalled 503 body held the retry up to the request's deadline, or for good without one.
Go 1.27's net/http drains up to 256 KiB for up to 50 ms in the background after `Close`
(`maybeDrainBody`, `net/http/transport.go`), which keeps HTTP/1 reuse.
