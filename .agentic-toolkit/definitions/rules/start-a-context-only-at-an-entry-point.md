---
description: Never call context.Background or context.TODO outside an entry point, a test or a test-kit package; take a ctx from the caller.
---

# Start a context only at an entry point

A library function that starts its own context drops the caller's cancellation, deadline and the
values logging writes into every record. `forbidigo` (`context.Background`, `context.TODO`) and
`noctx` enforce this in each project's `.golangci.yml`; take the `ctx` from the caller.

An entry point (a `main`, a command's execute function, a daemon runner) that must start one carries
`//nolint:forbidigo // <reason>` naming why. Test files and the test-kit packages
(`daemon/daemontest`, `daemon/servicetest`, `jobs/core/wakertest`, `commons/logging/logtest`) are
exempt, as are the nil-`ctx` guards of `commons/logging/logging.go`; each exemption is named in the
project's `.golangci.yml`.
