---
about: "closing an upgraded TLS connection because a context ended can end the blocked read with io.EOF, so httpclient's upgradedBody.Read returns the context's error instead"
saw:
  - source/httpclient/terminals.go
  - source/httpclient/timeout.go
---

`net/http` stops watching the request context once it hands over the connection of a 101, so `closeWhenDone`
(source/httpclient/terminals.go) closes the body when a context ends. `crypto/tls` sends close_notify before it
closes the socket, and a peer that answers in between ends the blocked read with a clean `io.EOF`, which
`io.Copy` reports as success. `upgradedBody.Read` turns an `io.EOF` met once the context has ended into that
context's error.

The rule belongs there, not in the timeout Filter's `deadlineBody` (source/httpclient/timeout.go): the caller's
own context closes the connection the same way, and `Request.Response` and `Client.RoundTrip` use
`closeWhenDone` without that Filter.
