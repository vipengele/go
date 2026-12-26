# An OpenAPI document drives an HTTP server

Status: accepted. It amends `0084-the-http-server-kit-has-a-fixed-middleware-order-and-pluggable-auth.md`:
which requests skip authentication may also be decided per request. The order is unchanged. Amended by
`0097-the-application-decides-who-may-run-an-operation.md`: the application's authorizer, not the
Principal, decides who may run an operation.

`httpserver/openapi` serves the operations of OpenAPI 3.1 documents and refuses everything else. Its
behaviour is one contract with the TypeScript server (vipengele/typescript ADR-0044), checked in both
repositories by the same cases.

- **A nested project, `source/httpserver/openapi`.** It means nothing without `httpserver`, and a
  service that does not use it resolves no OpenAPI library.
- **`httpserver` still authenticates.** The module only tells it which requests match an open
  operation, so an unknown path is 401 before it is 404 and an authenticator's own error handlers and
  responder keep working. The module configures the server it is given to, so forgetting a step is not
  possible; served any other way it refuses every request.
- **The handler alone decides what is open.** At `Build` the module is told whether the server
  authenticates and given its logger, and answers with what that one server serves: a handler, a
  predicate saying which requests skip authentication, and error handlers. With a predicate,
  `UnauthenticatedPaths`, the Builder's and an authenticator's, open nothing, so no listed path opens
  an operation the document secures. The configured state is in the handler returned, never in the API
  value, which still refuses every request served without `Build`.
- **The canonical-path rule does not cover the predicate.** ADR-0084 opens only a canonical path because
  the server cannot know how a handler routes. Here the handler itself answers, so the predicate is given
  the path as the client sent it, `%2F` and `..` included, and an open operation can have an escaped path
  parameter. The predicate and the routing have to be the same matching: one that differs opens a secured
  route to a caller without credentials.
- **Scopes are asked of the Principal** (ADR-0066), before the body is read.
- **`getkin/kin-openapi` reads and routes; `santhosh-tekuri/jsonschema` validates.** The second is the
  engine the first wraps. Used directly it compiles each schema once, at start-up, and an external
  reference or a pattern it cannot compile fails there. Through `kin-openapi`, such a schema falls back
  to a validator that ignores the 3.1 keywords, and custom formats recompile the schema on every
  request.
- **Operations are listed in code.** A controller returns its Operations, each pairing a method and a
  path with a typed handler, and start-up checks the list against the documents. A generator may write
  that list from comments; the module never needs it.

## Considered options

- **Asking the predicate about canonical paths only.** An open operation whose path parameter holds an
  escaped slash would answer 401.
- **`pb33f/libopenapi-validator`.** Its strict mode, needed to refuse undeclared query parameters,
  refuses a valid body described with `prefixItems`; `/pets/7/` matches `/pets/{id}`; and it brings
  34 modules to `kin-openapi`'s 10.
- **Authenticating inside the module.** Authentication would live in two places, and an authenticator
  that configures the server through its `Binding` would lose that.
- **Adding the predicate to `UnauthenticatedPaths`.** A listed path would open a secured operation,
  which then runs with no Principal.
- **A hook that registers through a Binding,** as an authenticator's factory does. The module would keep
  a "configured" flag on the API value, and one server built with authentication would mark the same
  value configured where it is mounted without any.
- **Matching methods to `operationId` by reflection.** Renaming a method breaks its route, and a wrong
  signature is found at start-up instead of by the compiler.
