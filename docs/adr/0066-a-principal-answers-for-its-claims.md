# A principal answers for its claims

Status: accepted. It supersedes these parts of
`0057-a-security-context-names-who-work-runs-as-and-the-code-that-authenticated-it-establishes-one.md`:
"no claim, role, permission", "only these constructors make one", and the rejected option "Claims,
roles or permissions on the Principal". The rest stands.

A server that enforces an operation's declared scopes has to ask someone whether the caller has them.
The application knows, and the Principal its authenticator returns is the one value of the
application's that reaches every place the question is asked. So `securityctx.Principal` is an
interface the application may implement, and it answers `HasClaim(ctx, claim) (bool, error)`.

- **A Claim is a type and a value.** `Claim` is an interface with `Type()` and `Value()`;
  `ScopeClaim(name)` makes one of type `scope`, the claim RFC 8693 names. Types and values are compared
  exactly.
- **The answer is live.** `HasClaim` takes a `ctx` and may return an error, so an implementation can
  read a store and a permission can change without re-authenticating, which is what ADR-0057 kept
  permissions off the Principal for. An error is not a refusal: a server answers 500, not 403.
- **No answer is no.** `User(id)` and `System(service)` still return a Principal, and it has no claims.
- **Who it is stays fixed.** `Establish` validates the kind and the ID and copies them into the
  Security context. Log records, `RunAs` and every identity comparison use the copy, so an
  implementation whose `ID()` changes cannot rewrite who the work ran as. `Principal()` returns the
  application's own value, which is the one asked for claims.

## Considered options

- **A sealed struct holding a permission check.** Keeps every authenticator compiling, but the
  application's own type is hidden behind the check and a handler cannot read it back.
- **`HasClaim(claim) bool`, as .NET's `ClaimsPrincipal` has it.** A failed lookup reads as a refusal,
  and claims have to be loaded when the caller is authenticated.
- **An authorizer registered with the server.** Each server and job runner would need its own, and one
  that is not registered leaves declared scopes unchecked.

## Consequences

- `securityctx.Principal{}` no longer compiles and the zero value is `nil`. `httpserver` and
  `jobs/core` change at `v0` with `!`.
- An implementation may hold a type that `==` panics on, so code compares kind and ID, never two
  Principals.
