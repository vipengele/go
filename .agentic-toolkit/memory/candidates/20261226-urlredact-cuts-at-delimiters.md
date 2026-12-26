---
about: "urlredact cuts error text at the delimiter a URL credential needs instead of recognising URLs, because each approach that recognised them leaked the next unknown form"
saw:
  - source/daemon/internal/urlredact/urlredact.go
  - source/daemon/internal/urlredact/urlredact_test.go
  - source/update/errors.go
---

Rewriting the URLs of the `*url.Error` values in a chain misses the URLs `update`'s own error types
print raw (`source/update/errors.go`), a quoted `Location` that does not parse and a masked password.
Matching URLs in the text misses relative URLs, JSON's `\/` and a server's body. `Text`
(source/daemon/internal/urlredact/urlredact.go) cuts a clause at its first `?`, `#` or userinfo `@`
and drops the body after `unexpected status N: `. `TestTextHoldsNoURLCredentialHoweverItIsPrinted`
runs a secret through a matrix of quotings and wrappers.
