# An MCP server's tasks live in the application's store, and the library never completes one

Status: accepted.

A tool of `mcp` may answer with a task of the `io.modelcontextprotocol/tasks` extension, whose result
the client polls for. The result often comes from outside the call, such as a person answering on a web
page, and the server runs as several replicas.

## The rule

- **The application writes, the library reads.** The tool handler saves the task itself and returns its
  ID. `tasks/get` reads it from the application's **Task store**. The library has no call that creates
  or completes a task and runs nothing for one.
- **Cancel is optional.** A store may implement it. Without it `tasks/cancel` is acknowledged and
  changes nothing, which the extension allows: cancellation is cooperative.
- **Access to a task is the application's.** The store gets the request's context, reads the caller from
  it and reports a task that the caller may not see as unknown. The library compares no owners.
- **A caller is required.** A request whose context holds no `securityctx.Principal` is refused, unless
  the application opts out by name.

## Considered options

- **A handler that keeps running and returns the result.** A restart loses the work, and a cancel that
  reaches another replica cannot stop it.
- **A completion call on the library.** It is a second way to write what the store already holds.
- **An owner on the task, compared by the library.** It fails closed, but it fixes who may see a task,
  and authorization is the application's (ADR-0097).

## Consequences

A store that forgets to check the caller leaves each task to anyone who has its ID, so task IDs are
unguessable and the threat model names the check as the application's.
