# A principal answers for its claims

Status: partly superseded by `0097-the-application-decides-who-may-run-an-operation.md`: a Principal
answers for no claims. The rest stands. It supersedes these parts of
`0095-a-security-context-names-who-work-runs-as-and-the-code-that-authenticated-it-establishes-one.md`:
"no claim, role, permission", "only these constructors make one", the zero value and the `Validate()`
method, and the rejected option "Claims, roles or permissions on the Principal". The rest stands.

A server that enforces an operation's declared scopes has to ask someone whether the caller has them.
The application knows, and the Principal its authenticator returns is the one value of the
application's that reaches every place the question is asked. So `securityctx.Principal` is an
interface the application may implement, and it answers `HasClaim(ctx, claim) (bool, error)`.

- **A Claim is a type and a value.** `Claim` is an interface with `Type()` and `Value()`;
  `ScopeClaim(name)` makes one of type `scope`, the claim RFC 8693 names. Types and values are compared
  exactly.
- **The answer is live.** `HasClaim` takes a `ctx` and may return an error, so an implementation can
  read a store and a permission can change without re-authenticating, which is what ADR-0095 kept
  permissions off the Principal for. An error is not a refusal: a server answers 500, not 403.
- **No answer is no.** `User(id)` and `System(service)` still return a Principal, and it has no claims.
- **Who it is does not change, by contract.** An implementation returns the same `Kind()` and `ID()`
  for as long as it is in use, and its methods may be called concurrently. `Establish` validates both
  once; log records and `RunAs` read them from the Principal, and `Principal()` returns the
  application's own value.

## Considered options

- **A sealed struct holding a permission check.** Keeps every authenticator compiling, but the
  application's own type is hidden behind the check and a handler cannot read it back.
- **`HasClaim(claim) bool`, as .NET's `ClaimsPrincipal` has it.** A failed lookup reads as a refusal,
  and claims have to be loaded when the caller is authenticated.
- **An authorizer registered with the server.** Each server and job runner would need its own, and one
  that is not registered leaves declared scopes unchecked.
- **Copying the kind and the ID into the Security context.** It guards against an implementation whose
  `ID()` changes, but only the application writes one, and it already decides who the caller is. Two
  places would then name the identity.

## Consequences

- `securityctx.Principal{}` no longer compiles and the zero value is `nil`, which `Validate(principal)`,
  a function in place of the method, refuses. `httpserver` and
  `jobs/core` change at `v0` with `!`.
- An implementation may hold a type that `==` panics on, so code that did not
  create both compares kind and ID, never two Principals.
