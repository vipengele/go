---
description: Code that performs or receives an operation starts its own unit of work with execctx; Child and Execute never start a Correlation ID.
---

# Start a unit of work for each operation

A Correlation ID names one operation across services (ADR-0064), and only a unit of work starts one:
`Child` and `Execute` keep the ID of the node the context holds, so under the static root they have
none. Work that serves many operations under one ID makes their log records indistinguishable.

## Applies to

Every project of `source/` where an operation begins: a request, a command, a queued job, a message
or one run of a daemon Runner's work.

## Example

- New operation: `execctx.NewUnitOfWork(ctx)` (call `done`), or `execctx.ExecuteUnitOfWork`.
- Operation received with an ID: `execctx.ContinueFrom(ctx, upstreamID, correlationID)`.
- A step inside an operation: `execctx.Child` or `execctx.Execute`.
