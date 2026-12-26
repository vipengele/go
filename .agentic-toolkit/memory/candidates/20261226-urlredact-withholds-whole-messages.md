---
about: "urlredact renders an error's chain and withholds whole messages, because every approach that looked for where a URL starts or ends in the text leaked the next unknown form"
saw:
  - source/daemon/internal/urlredact/urlredact.go
  - source/daemon/internal/urlredact/urlredact_test.go
  - source/daemon/telemetry/observer.go
  - source/update/errors.go
---

Rewriting the URLs of the `*url.Error` values in a chain misses the URLs `update`'s own error types
print raw (`source/update/errors.go`), a quoted `Location` that does not parse and a masked password.
Matching URLs in the text misses relative URLs, JSON's `\/` and a server's body. Cutting each clause
at its first `?`, `#` or `@` leaks what follows a ": " inside a URL. `Error`
(source/daemon/internal/urlredact/urlredact.go) keeps or withholds each error's own message whole;
`suspect` answers only whether, never where. The cost is over-withholding: a wrap message with a
"pkg: " prefix and an `@` later, such as a systemd instance name, goes too. An error flattened with
`%v` has no chain and is withheld whole. `TestTextHoldsNoURLCredentialHoweverItIsPrinted` runs a
secret through a matrix of quotings and wrappers.
