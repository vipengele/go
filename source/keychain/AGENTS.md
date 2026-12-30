# keychain

`go.vipengele.org/keychain`: a small store of secrets in the macOS Keychain, through
`/usr/bin/security`. Read `doc.go` first: it says who can read a stored secret. It requires no sibling
project and nothing outside the standard library.

## Commands (run from `source/keychain`)

```bash
go build ./...
go vet ./...
GOOS=darwin go vet ./...
go test -race -shuffle=on ./...
gofmt -l .
golangci-lint run
GOOS=darwin golangci-lint run
go mod tidy
```

## Structure

- `keychain.go` — `New(opts...)`, `WithFile(path)`, `Store` (`Set`, `Get`, `Delete`), `ErrNotFound`,
  `ErrUnsupported` and the bounds. Everything but running `security` is here, so Linux tests it.
- `security_darwin.go` — `runSecurity`, the one place that starts a process. `security_other.go` — no
  `runFunc`, which makes every call `ErrUnsupported`. Their build tags are exact mirrors.

## Rules

- A secret reaches `security` on standard input only, as base64. Never pass it as an argument, and never
  put it, or anything `security` printed, in an error: on a line it cannot read, `security` quotes it.
- What goes into the line of `setCommand` is constant, base64, or has passed `checkQuotable`. The
  parser is `split_line` in Apple's `SecurityTool/macOS/security.c`.
- `security -i` reads a line into 4096 bytes (`MAX_LINE_LEN`) and runs the rest of a longer one as
  another command. Raising a bound or adding a flag has to keep
  `TestTheLongestCommandIsWellUnderTheLimit` passing.
- `security` exits with the low byte of its `OSStatus`. A missing item is 44; a missing keychain file is
  44 too, because `security` drops the error of its search.

## Tests

- `keychain_test.go` — encoding, validation and commands against a fake run of `security`
  (`WithRun` in `export_test.go`), on every platform.
- `security_darwin_test.go` — the real `security`, on a keychain file each test creates and deletes, never
  the login keychain. These tests must not skip and only macOS runs them; on another system
  `GOOS=darwin go vet ./...` is the only check they get. The `test-keychain` job of
  `.github/workflows/ci-test.yml` names each of them: add a new test there, or CI does not check that
  it passed.
- `example_test.go` — compiled, not run, since it uses the login keychain.
