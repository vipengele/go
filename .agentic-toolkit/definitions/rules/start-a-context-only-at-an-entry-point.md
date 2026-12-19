---
description: Never call context.Background or context.TODO outside an entry point, a test or a test-kit package; take a ctx from the caller.
---

# Start a context only at an entry point

`forbidigo` bans `context.Background` and `context.TODO` in every project's `.golangci.yml`, and
`noctx` bans HTTP requests and commands built without a context. A library function that starts its
own context drops the caller's cancellation, deadline and execution context (the values logging
writes into every record).

An entry point (a `main`, a command's execute function, a daemon runner) that must start one carries
`//nolint:forbidigo // <reason>` naming why.

## Applies to

- Non-test Go code in every project under `source/`. `_test.go` files are excluded from both linters.
- Test-kit packages (`daemon/daemontest`, `daemon/servicetest`, `jobs/core/wakertest`, `commons/logging/logtest`) and the nil-`ctx` guards of `commons/logging/logging.go` are the other exemptions, each named in its project's `.golangci.yml`.

## Example

```go
// Bad: ignores the caller's cancellation.
resp, err := client.Get(url)

// Good: the ctx comes from the caller.
req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
```
