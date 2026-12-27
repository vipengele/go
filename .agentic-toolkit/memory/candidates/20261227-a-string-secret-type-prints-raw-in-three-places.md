---
about: "a secret held in a string type with Format and MarshalText still prints in clear from an unexported struct field, under %p, and as a JSON map key"
saw:
  - source/github/credential.go
  - source/github/client_test.go
---

- `github.Token` is a string type whose `Format` and `MarshalText` write a placeholder
  (`source/github/credential.go`).
- `fmt` calls no method on a value it reaches through an unexported field, and handles `%p` before
  `Formatter`; `encoding/json` writes a map key of string kind without calling `MarshalText`. Each
  prints the token, and the comment of `Token` says so.
- A test that holds the value in an exported field passes over all three.
