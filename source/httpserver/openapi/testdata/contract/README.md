# Contract cases

The `*.json` files here are the contract of a server that serves the operations of OpenAPI 3.1
documents and refuses everything else. A server in any language runs the same files. This page is
everything a runner needs.

## A file

```json
{ "documents": { "<name>": { "openapi": "3.1.0" } }, "cases": [ { "name": "..." } ] }
```

`documents` holds OpenAPI documents by name, for the cases of the file to share. `cases` is not empty.
A member this page does not name is an error: a runner rejects the file.

## A case

| Member | Meaning |
|---|---|
| `name` | The behaviour the case protects; unique within its file. |
| `documents` | Names of the documents the server is built with, in this order. |
| `server` | The configuration of the server. Optional. |
| `handlers` | A list of handlers, each with its `operation` and `respond` or `refuse`. Optional. |
| `catchAll` | What serves every declared operation without a handler, with `respond` or `refuse`. Optional. |
| `request`, `expect` | The request to send to the built server, and what comes of it. |
| `startup` | Given in place of `request` and `expect`: building the server fails. |

An **operation** is written `"METHOD path"`, the method in upper case and the path as its document
writes it, such as `"GET /pets/{id}"`.

### `server`

| Member | Meaning | When absent |
|---|---|---|
| `authenticator` | The accepted bearer tokens, each with its principal. | The server has no authenticator. |
| `allowedHosts` | Hosts served in addition to `localhost`. | None. |
| `allowedOrigins` | Origins served. | A request with an `Origin` header is refused. |
| `cors` | `methods` and `headers` a preflight from an allowed origin is granted. | CORS is not configured. |
| `maxBodyBytes` | The largest request body, in bytes. | The server's default, which is larger than any body here. |

The authenticator accepts a request with `Authorization: Bearer <token>` for a listed token, whatever
security scheme a document names, and refuses every other. A principal has `scopes`, the scopes it
holds, or `claimsFail: true`: asking it whether it holds a scope fails. An absent member is empty or
false. The server has no health checks registered.

### Handlers

`respond` answers with `status`, and with `body`, a string sent byte for byte, under the content type
`contentType`. Without `body` there is none. `refuse` has the handler refuse the request the way the
server's handlers refuse one, with `status` and `code`.

### `request`

| Member | Meaning |
|---|---|
| `method` | The method. |
| `target` | The request target, sent exactly as written: escapes are not decoded or normalised. |
| `headers` | Header names and values. `Host` is `localhost` unless given. |
| `body` | The body as text, sent with its length. When absent the request has no body. |

No other header that changes the answer is sent; in particular no `Content-Type` is added.

### `expect`

| Member | Meaning |
|---|---|
| `status` | The status of the response. Absent only with `preflightGranted`. |
| `operation` | The operation whose handler runs. When absent, no handler runs. |
| `catchAll` | Whether that handler is `catchAll`. Absent is false. |
| `code` | The `code` of the refusal. |
| `errors` | A list of `{in, path}`: exactly where the errors of the refusal are. Absent is not checked. |
| `allow` | The methods of the `Allow` header, in any order. |
| `body` | The whole body of the response; `""` is none. Not given with `code` or `errors`. |
| `preflightGranted` | The status is 2xx and `Access-Control-Allow-Origin` is the request's `Origin`. |

A request served by the `GET` operation of its path, a `HEAD` request included, reports that
operation. `errors` is compared as a set of `(in, path)` pairs: how many failures a server lists for
one place, and their messages, are its own.

A parameter's text is read as a type its schema names, or implies when it names none, and where the
schema refuses that, as a type it only implies (by `enum`, `const` or a numeric keyword) or as the
string it is written as when the schema names or implies a string.

A JSON body in which an object repeats a name is refused as malformed JSON, whichever of the members
the schema allows: a request with a 400, a response with a 500.

A server lists at most 100 errors in a refusal, and the JSON Pointer of an error in a body has at most
1024 bytes: a longer one is that of the innermost enclosing value that fits. Which errors of more than
100 it lists is its own.

A request body checked against a schema nests at most 100 levels of arrays and objects: `[]` is one
level and `[{}]` two. A deeper one is refused with a 400 whose only error for the body has an empty
path, whatever else is wrong with the body.

A server may answer a large invalid body with a single error for the body, whose path is empty. What
counts as large, by the number of values or by their depth, is its own. A body nested within the bound
is never refused for its size when it is valid.

A response with a status of 400 or above, in a case without `body`, to a method other than `HEAD`, is
a refusal. The runner checks that it is `application/problem+json` with non-empty `type`, `title`,
`detail`, `instance` and `request_id`, a `status` equal to the response's and a `code` equal to
`expect.code`, which the case gives, and that only a 400 has `errors`. A response to `HEAD` has no
body on the wire, so such a case gives neither `code` nor `errors`.

### `startup`

`problems` lists the kinds of problem the failure reports, compared as a sorted set without
duplicates.

| Kind | Problem |
|---|---|
| `invalid_document` | A document that is not valid OpenAPI 3.1. |
| `duplicate_operation` | One method and path in two documents. |
| `dynamic_ref` | A use of `$dynamicRef`. |
| `external_ref` | A `$ref` that leaves its document. |
| `reserved_path` | A declaration of `/livez` or `/readyz`. |
| `invalid_schema` | A schema that does not compile. |
| `unsupported_style` | A parameter serialised in a way that is not converted. |
| `missing_handler` | A declared operation without a handler, with no `catchAll`. |
| `unknown_operation` | A handler naming no declared operation. |
| `duplicate_handler` | A second handler for one operation. |
| `missing_authenticator` | Declared security on a server without an authenticator. |

## What these files leave to each language

Behaviour that JSON cannot express is tested by each server in its own language: that a refused
caller's body is not read, what is logged and that no value of a request or response is in it, that
part of a response is discarded when its handler fails, and how the server is put together in code.
The Go server covers these in the tests beside its sources, such as
`TestScopesAreAskedBeforeTheBodyIsRead`, `TestRefusedResponseIsLoggedOnceWithoutItsValue`,
`TestHeldResponseIsDiscarded`, `TestAPIServedDirectlyRefusesEverything`,
`TestSecuredOperationWithoutAPrincipalFailsClosed`, `TestListedUnauthenticatedPathsOpenNothing` and
`TestEachBuildStandsAlone`.
