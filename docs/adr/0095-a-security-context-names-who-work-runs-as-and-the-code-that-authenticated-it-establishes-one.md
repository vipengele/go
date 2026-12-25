# A security context names who work runs as, and the code that authenticated it establishes one

Status: accepted. It builds on `0056-an-execution-context-travels-in-every-context-and-only-its-id-crosses-services.md`
and amends the `Authenticator` of
`0084-the-http-server-kit-has-a-fixed-middleware-order-and-pluggable-auth.md` and the authenticator
of `0094-jobs-is-a-group-of-projects-woken-from-outside-the-database.md`, each of which
authenticates a caller and returns nothing that says who it was.

Work in a service runs as someone: a user, or the service itself. Nothing carries that today, so a
function deep in a call tree cannot tell, a log record cannot say, and a call to another Deployment
cannot pass it on in a form the callee can trust (vipengele/go#489). The Execution context carries
what the work learns about itself and is forgeable by design (any code may declare the same key and
set it); who the work runs as must not be.

## The rule

- **A package of `commons`.** `commons/securityctx`, standard library, `commons/execctx` and
  `commons/clock` only, placed as ADR-0056 and ADR-0040 place `commons/execctx`. A project of its own
  would have `commons/logging` require a sibling that requires `commons`.
- **A Security context is an immutable value under a key only the package holds.** Its fields are
  unexported and its zero value is invalid. It holds its own ID (32 hex digits from `crypto/rand`),
  the ID of the Execution context it was established in, the time (a `commons/clock` Clock) and the
  place (function, file and line of the caller of the constructor, from `runtime.Caller`, as an
  Execution context's Entry point), its **Principal** and the Security context it was run from. The
  Execution context's own ID and its Isolated root are independent of it: a Security context survives
  into the root `Isolated` starts, and keeps the ID it was established in. It is
  not an Execution context property, since a property can be set by any code that names its key.
- **A Principal is a user or a system actor, and nothing else.** `User(id)` and `System(service)`; no
  claim, role, permission, name or credential, and no third kind for an unknown identity. A Principal
  has no exported field, so only these constructors make one; its zero value is invalid, and
  `Validate()` reports an invalid one. Establishing rejects an invalid Principal: a user ID that is
  empty, over 256 bytes or holds a control character, and a service that `execctx.ValidServiceName`
  does not accept.
- **Establishing is an exported constructor and the caller answers for it.** `Establish(ctx,
  principal)` returns a `ctx` holding a Security context run from the one `ctx` holds, when it holds
  one. It returns an error when `ctx` holds no Execution context, since a Security context that
  cannot be joined to the records of its work breaks the audit trail it is for. No check restricts
  who may call it: the code that does has authenticated the Principal, as the code that calls
  `os.Remove` has decided to delete a file. The guard is that nothing else builds one, through the
  types, with no field to write and no literal to compose.
- **Logging reads it through `securityctx.Attrs(ctx)`,** as it reads `execctx.Attrs`, in the one
  handler that already adds the execution context, so a record is enriched once.
- **Reading never invents.** `From(ctx)` returns the Security context and whether `ctx` holds one. A
  `ctx` that holds none grants nothing and no function treats it as a system actor.
- **`RunAs(ctx, principal, fn)`** runs `fn` under a new Security context run from the current one and
  returns an error, without calling `fn`, when `ctx` holds none or its Principal is a user. A user
  never changes who it runs as.
- **Every record carries it.** The handler of `commons/logging` writes the group `security_context`
  with `id`, `principal_kind` (`user` or `system`) and `principal_id` (the user's ID or the service),
  beside the `execution_context` group and outside the redactor, which sees them. A Principal ID is an
  opaque identifier; an application that puts a name or an email in one is wrong, and the Redacting
  logger is the backstop, not the licence. `execctx.NewKey` refuses the name `security_context` and
  its prefix.
- **Authenticators return a Principal.** `httpserver`'s `Authenticator` is
  `Authenticate(*http.Request) (securityctx.Principal, error)`, and `RequireAuth` establishes the
  Security context once the check passes and hands the next handler the request holding it. A request
  that cannot be established for want of an Execution context is a server error, not a pass.
  `BearerToken(token, principal)` names the Principal a holder of the token is, and with an invalid
  Principal it authenticates no request, as it does with an empty token. `jobs/core`'s
  `Authenticator.Verify` returns a `securityctx.Principal`, and `BearerAuthenticator` and
  `NoopAuthenticator` are built with the one they stand for, and one built with none authenticates no
  request; `Principal{Subject}` and
  `BearerSubject` go. `Verify` still only authenticates, and the code that serves the request
  establishes.
- **Process entry points establish nothing.** `cli/core` and the `daemon` do not give a process a
  system Principal: a Security context begins where the work is authenticated, and a process start
  authenticates nothing.

## Considered options

- **An Execution context property.** Rejected: any code names the same key and sets it, so the
  Principal could be forged by the code it describes.
- **A capability value, `Establisher`, handed to authenticators and built only at the composition
  root.** Rejected. It moves the exported constructor one step back and adds a type every
  authenticator takes, for a guarantee against in-process code the platform trusts anyway.
- **An analyzer or `forbidigo` rule banning `Establish` outside allowlisted paths.** Rejected: each
  new authenticator edits the allowlist, a `nolint` bypasses it as it does the ban of ADR-0056, and
  it checks a decision the caller already owns.
- **An optional second interface for authenticators that name a Principal.** Rejected: an
  authenticator that does not implement it passes a request on with no Security context, which is the
  gap this closes. Nothing outside `httpserver` implements `Authenticator`.
- **An anonymous Principal for authenticated callers of unknown identity.** Rejected: the platform
  defines a Principal as a user or a system actor, and absence of a Security context already says
  unauthenticated.
- **A system Principal for every process, at `ExecuteIsolated`.** Rejected: it would make
  unauthenticated work look authenticated and let `RunAs` succeed anywhere.
- **A generic record-enricher hook in `commons/logging`, with `securityctx` a project of its own.**
  Rejected: a logger built without the hook omits the identity silently.
- **Claims, roles or permissions on the Principal.** Rejected: what an identity may do belongs to
  the code that serves the work, so it can change without re-authenticating.

## Consequences

- `commons` gains a package, which `bump_on: all` releases every dependent for.
- `httpserver` changes at `v0` with `!`: `Authenticator.Authenticate` returns a Principal and
  `BearerToken` takes one. `jobs/core` changes at `v0` with `!` and requires `commons`.
- A Security context does not cross services here: the callee rebuilds one from a verified token
  (vipengele/go#489), and the plain headers of ADR-0056 stay labels.
- `httpserver` establishes inside `Log` and `Recover`, so the access record and a recovered panic's
  record carry the execution context and no security context; a record written by a handler or
  below it carries both.
- Nothing in the repository calls `jobs/core`'s `Verify` yet, so no job runs under a security
  context until the service that serves jobs establishes one.
- A goroutine started without the `ctx` runs as no one, as it carries no Execution context.
