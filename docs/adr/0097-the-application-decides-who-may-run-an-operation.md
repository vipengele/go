# The application decides who may run an operation

Status: accepted. It supersedes the claims of `0066-a-principal-answers-for-its-claims.md` (`Claim`,
`ScopeClaim` and `HasClaim`); that a Principal is an interface the application may implement, with an
identity that does not change, stands. It replaces "Scopes are asked of the Principal" in
`0067-an-openapi-document-drives-an-http-server.md`.

Asking a Principal for a claim makes the authenticator answer for permissions: whoever says who the
caller is has to return a value that also knows what the caller may do. It also makes the server
interpret the document. It asked for scopes only, so an operation secured with an API key asked for
nothing and admitted every authenticated caller, and so did every alternative beside one without scopes.
The server cannot repair that, because it does not know which scheme a caller came with.

So the two questions have two answers. The `Authenticator` of `httpserver` says who is calling. An
`Authorizer`, which the application gives the API of `httpserver/openapi`, says whether that caller may
run an operation:

```go
Authorize(ctx context.Context, caller securityctx.Principal, operation *Declaration) (bool, error)
```

- **It is given everything the document declares**: the method, the path, the operationId and every
  security alternative with its schemes and scopes. The server gives none of them a meaning, so the
  application can use OAuth scopes, API keys, roles or rules of its own.
- **The caller is the authenticator's own value**, so the application's two halves can pass what they
  need between them in its type, such as the scheme or the tenant.
- **It is asked before the parameters and the body are read.** No is a 403; an error is a 500, since it
  is not a refusal. What depends on the content of the request is the handler's to check.
- **A server without an authenticator or without an authorizer answers a secured operation 401.** Nobody
  can be let in, so nothing is left unchecked. `Build` succeeds and logs a Warn, since the open operations
  can be served.

## Considered options

- **Refusing at `Build` an operation secured without scopes, or alternatives of which only some have
  scopes.** It refuses valid documents, and the server still interprets the rest.
- **The authenticator reporting which scheme a caller used.** The server could then match alternatives,
  but every authenticator would have to know the names the documents give the schemes, and rules other
  than scopes would still have no place.
- **One interface that authenticates and authorizes.** A server that serves no operations has nothing to
  authorize, and one authenticator serves several APIs with different rules.
- **Failing `Build` without an authenticator or an authorizer.** It fails closed as the 401 does, and
  stops a service whose open operations could be served.

## Consequences

- A service with a secured operation has to write an authorizer. One that returns true admits every
  authenticated caller, and that is then written in the service.
- Nothing asks a Principal for a claim, so claims leave `commons/securityctx`.
- The contract shared with the TypeScript server (vipengele/typescript ADR-0044) states what the
  authorizer is asked and what each answer gives, not what a scope means.
