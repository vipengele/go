# filelock

`go.vipengele.org/filelock`: an exclusive lock on a file that the operating system releases when its
holder exits, for the single-instance guard of a daemon and for serialising a check and a
replacement. Read `doc.go` first, then `docs/adr/0019-the-file-lock-is-its-own-project-filelock.md`
at the repo root. It requires no sibling project; its only dependency is `golang.org/x/sys`.

## Commands (run from `source/filelock`)

```bash
go build ./...
go vet ./...
GOOS=windows go vet ./...
GOOS=plan9 go vet ./...
go test -race -shuffle=on ./...
gofmt -l .
golangci-lint run
go mod tidy
```

## Structure

- `New(path, opts...)`, `NewNoop()`, `Locker`, `ErrUnsupported`, `ErrLocked` (`filelock.go`) — `TryLock`
  opens the file and makes one `tryLock` attempt, with no context and no polling: held is an error
  wrapping `ErrLocked`, and the file is closed on every failure. `Lock` opens the file at 0600,
  then tries every `pollInterval` until it holds the lock, an attempt fails or the context is
  done. The context is checked before every attempt, so a done context fails even a free lock. The
  lock file is never removed and the directory is never created.
- `WithInheritedOwner()` (`filelock.go`, `owner_unix.go`, `owner_other.go`) — for euid 0, a lock
  file this call creates gets the directory's owner. `openOwned` works inside one `os.Root`, creates
  the file under a temporary name, changes its owner through that handle and links it into place,
  because the directory belongs to an account that may swap a file, a link or the directory
  meanwhile; keep it so. A directory root owns takes a plain create instead, which needs neither
  owners nor hard links of the file system.
- `lockCalls` (`filelock.go`) — the platform's part: `tryLock` (one non-blocking attempt) and
  `unlockFile`. Tests replace them with `withLockCalls`, reached through `export_test.go`
  (`WithLockCalls`, `NewWith`, `PollInterval`). The seam is a struct field and not a package
  variable, because `gochecknoglobals` is on.
- `lock_unix.go` — `flock` on linux, darwin, freebsd, netbsd, openbsd and dragonfly.
  `lock_windows.go` — `LockFileEx`. `lock_other.go` — `tryLock` returns `ErrUnsupported`.

## Build tags

`lock_unix.go`'s tag and `lock_other.go`'s negation must stay exact mirrors, with `windows` added
inside the negation because `lock_windows.go` covers it. A system in neither list, or in both,
breaks the build or links two `tryLock`s. Change the lists in both files together, and in
`lock_process_test.go`, `lock_unix_test.go` and `owner_unix_test.go`, which carry the unix tag.
`owner_unix.go` and `owner_other.go` split on the `unix` tag instead: they need `syscall.Stat_t`, not
a lock.

## Tests

- `filelock_test.go` — the shared loop against fake lock calls, on every platform.
- `owner_unix_test.go` — the owner of a created lock file. `WithRootCalls` takes root's path as any
  account; `TestRootGivesTheLockFileAway` changes real owners and skips unless it runs as root, as
  the `test as root` step of `ci-test.yml` does, which names it.
- `lock_unix_test.go` — real `flock` between lockers in one process.
- `lock_process_test.go` — cross-process: `TestMain` re-executes the test binary as a lock holder
  when the `FILELOCK_TEST_CHILD` sentinel is set and runs no tests in that mode. It checks that a
  holder excludes the parent (`Lock` waits, `TryLock` is `ErrLocked`) until it exits and that a
  killed holder releases the lock.
- `example_test.go` — runnable examples; their `// Output:` check needs a supported platform.

## Gotchas

- `depguard` in `.golangci.yml` allows the standard library, `golang.org/x/sys` and this module,
  nothing else. Every dependent inherits what is added here.
- `lock_windows.go` makes this project one CI tests on Windows: its suite runs on the gated
  `windows-latest` job, and `GOOS=windows go vet` runs in `ci-build.yml` and `toleo-build.yml`
  (ADR-0030). There `filelock_test.go` and the examples run, the examples taking real `LockFileEx`
  locks; `lock_process_test.go` and `lock_unix_test.go` carry the unix tag and do not.
