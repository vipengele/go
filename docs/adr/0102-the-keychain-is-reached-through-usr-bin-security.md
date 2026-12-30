# The Keychain is reached through `/usr/bin/security`

Status: accepted.

A command-line tool that signs a person in holds a secret, such as a refresh token, between runs.
`go.vipengele.org/keychain`, the project `source/keychain`, stores small secrets in the macOS Keychain.
It uses the standard library only and requires no sibling. On another system `Set`, `Get` and `Delete`
fail with `ErrUnsupported`.

## The rules

- **`/usr/bin/security` does the work.** The package runs it by that absolute path and links no
  framework, so it needs no cgo.
- **A secret goes to `security` on standard input, never as an argument,** which other accounts of the
  machine could see in the list of processes. `Set` writes one `add-generic-password` line to
  `security -i`.
- **The service and the account are not secret.** `Get` and `Delete` pass them to `security` as process
  arguments, which other accounts can see, so neither may hold anything private, such as an email
  address. An application uses an opaque name.
- **A value is stored as base64 behind the prefix `base64:`,** so none of its bytes is read as part of a
  command and any string can be stored. `Get` refuses an item without the prefix.
- **Every part of the line is bounded.** `security -i` reads a line into 4096 bytes and runs the rest of
  a longer one as another command. A value is at most `MaxValueLen` (2048) bytes, a service and an
  account `MaxNameLen` (128) each and a keychain path `MaxFileLen` (512), which keeps the longest line
  well under that. The service, the account and the path also hold no control character, double quote or
  backslash, so they cannot end the quotes they are written in.
- **Nothing `security` prints on standard error is kept.** It can quote a command it was given. An
  error names the service and the exit status, never the secret or the account.

## Considered options

- **The Keychain API.** It needs cgo, so building a tool that uses it takes a C toolchain and the macOS
  SDK. It also trusts the program that created an item: an application without an Apple team is another
  program after each build, so an item is tied to the one build that wrote it.
- **The secret as an argument of `add-generic-password`.** Rejected: other accounts can read the
  arguments of a process.

## Consequences

- **Any program the user runs can read a stored secret, with no prompt.** The Keychain trusts
  `/usr/bin/security`, which created the item, and every program can run it. The Keychain keeps the
  secret encrypted on disk and away from other accounts. An application that has to keep a secret from
  the user's other programs cannot use this package.
- An application without an Apple team reads its secrets after an update.
- A secret longer than `MaxValueLen` cannot be stored.
- The tests of the real `security` run on macOS only, in the `test-keychain` job of `ci-test.yml`.
