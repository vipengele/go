# One correlation ID follows an operation, and the root context is started once

Status: accepted. It amends `0056-an-execution-context-travels-in-every-context-and-only-its-id-crosses-services.md`
(what crosses, how a root is made, and the names of the functions that start a node) and
`0095-a-security-context-names-who-work-runs-as-and-the-code-that-authenticated-it-establishes-one.md`
where it names `Isolated` and `ExecuteIsolated`.

An operation that passes through several services is followed by searching their logs for one value.
A caller that sends only the ID of its own Execution context gives its direct neighbour that value
and nobody further on.

## The rule

- **A Correlation ID per operation.** It is created where an operation starts and every service
  forwards it unchanged in `X-Correlation-Id`. Records carry it as `correlation_id`.
- **The Upstream service is named beside it.** `X-Upstream-Id` holds the sender's Execution context
  ID, kept as the Remote parent and in `execution_context.chain`, and logged as `upstream_id`;
  `X-Upstream-Service` holds its Service name, logged as `upstream_service`. Both are sent even when
  there is no Correlation ID. Received values are labels: accepted when well-formed, ignored
  otherwise, never used to decide access.
- **A unit of work starts an ID explicitly.** `NewUnitOfWork` starts a new Correlation ID and
  `Child` inherits it. `httpserver` starts one for a request that brings none, `cli/core` for a
  command, and a job worker for a run of a job that was queued with none. A queued job carries the
  Correlation ID of whatever queued it. It is never inferred from the shape of the context tree.
- **One static root.** `Start` creates it once at the process's entry point, runs the caller's
  initialiser and then freezes its properties. A second `Start` fails, and a failed initialiser
  leaves it unfrozen. The root has no Correlation ID. No call creates another root, so there is no
  isolated execution. A `context.Context` that holds no node still has none.
- **The request ID does not cross.** A server generates it per request received; a client record
  carries the called service's `X-Request-Id` from the response as `downstream_request_id`.

TypeScript follows the same model, field names and log levels.

## Considered options

- **Each service sends its own context ID** (ADR-0056). A search reaches one hop.
- **Infer the start of an operation from the tree**, such as any child of the root. An extra level
  silently shares one ID across unrelated work.
- **Isolated roots.** Nothing needs a second root once an operation has its own Correlation ID.
- **A client-generated `X-Request-Id`.** The server's response already names the exact record.

## Consequences

- Breaking at `v0` for `commons`: `Entry` becomes `Child`, `Isolated` goes, and the service name
  header changes.
- A process has one root. Its service name is the default, and a unit of work or a child may name
  its own, as a daemon's runners and a command do. Tests start a root through a test kit that resets
  it, and those tests do not run in parallel.
- During a mixed-version rollout an older sender's ID is read as a Correlation ID, an older
  receiver reads a newer sender's Correlation ID as the ID of its Remote parent, and in both
  directions the service name is lost. Chains and correlation hold only once every service in the
  call path runs the new version.
