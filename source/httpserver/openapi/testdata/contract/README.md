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
| `authenticator` | A list of the accepted bearer tokens. | The server has no authenticator. |
| `authorizer` | What the authorizer decides about the caller of each token: `allow`, `refuse` or `fail`. | The server has no authorizer. |
| `allowedHosts` | Hosts served in addition to `localhost`. | None. |
| `allowedOrigins` | Origins served. | A request with an `Origin` header is refused. |
| `cors` | `methods` and `headers` a preflight from an allowed origin is granted. | CORS is not configured. |
| `maxBodyBytes` | The largest request body, in bytes. | The server's default, which is larger than any body here. |

The authenticator accepts a request with `Authorization: Bearer <token>` for a listed token, whatever
security scheme a document names, and refuses every other. The caller is the user whose ID is the token.
The server has no health checks registered.

The authorizer is the application's: the server asks it whether the caller may run a secured operation,
and gives the schemes and scopes of the document no meaning of its own. `fail` is an authorizer that
cannot tell. A secured operation is a 401 on a server without an authenticator or without an authorizer;
building such a server succeeds.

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
| `asked` | What the authorizer is asked, once: the `caller`, the `operation` and its `security`, as the document writes it. When absent, it is not asked. |
| `preflightGranted` | The status is 2xx and `Access-Control-Allow-Origin` is the request's `Origin`. |

A request served by the `GET` operation of its path, a `HEAD` request included, reports that
operation. `errors` is compared as a set of `(in, path)` pairs: how many failures a server lists for
one place, and their messages, are its own.

A parameter's text has at most two readings: the number or boolean it is written as in JSON, and the
string it is. A schema *names* the types of `type`, and *implies* those of the values of `enum` and
`const`, and a number by a numeric keyword, itself or through `$ref`, `allOf`, `anyOf` and `oneOf`. The
value is the first of these that the schema accepts:

1. the number or boolean, when its type is named;
2. the string, when a string is named;
3. the number or boolean, when its type is implied;
4. the string, when a string is implied, any type is named, or there is no other reading.

An integer outside the signed 64-bit range is a number only where `number` is named, or is implied and
`integer` is not named. Elsewhere it is refused, unless a string is named or implied. A number written with
more than 1000 characters, or with an exponent of more than three digits, counts as such an integer,
whatever its value. Where `integer` is named or implied, an implied `number` is no reading of a number that
has a fraction, or is that long, and rounds to an integer in 64-bit floating point.

A parameter whose schema names an array is one. Each item is read by the same rule against the
`prefixItems` or `items` schemas that apply at its position, and is the first reading when they accept
none. The whole array is then judged. Under `anyOf` and `oneOf` there is one such array for each choice of
branches that allows an array, in the order of the document; choices with the same schemas for the items
are one, and more than 16 are an `unsupported_style`. The value is the first array accepted, or else the
text of a single item, read as a value that is no array.

An array with more items than its choice of branches allows is not tried, and none of its items is judged. A
choice allows as many as the smallest `maxItems` (the longest array of an `enum` or a `const` counting as one) of the schemas that apply together, and choices that are one
as many as the largest of theirs.

Nothing else is tried, so these are refused although the document allows them:

- an array valid only with an item that is not the first reading its position accepts, as `uniqueItems`,
  `contains`, `oneOf`, `not` and an `enum` or `const` of arrays can demand;
- an item whose type is given only by `contains`, an `enum` or `const` of arrays, `if`, `then`, `else`,
  `not` or `unevaluatedItems`;
- for a parameter that can be an array, a string with a comma in it;
- a number that a numeric keyword refuses, where no type is named and the string would be allowed.

A list-form `items`, of draft 7, gives no types per position either: its document is an `invalid_document`.

A query parameter that is not declared is refused. One named by an `apiKey` security scheme with `in: query`
counts as declared where the security in effect for the operation names that scheme: its value is not
checked, nor given to the handler among the parameters.

A JSON body in which an object repeats a name is refused as malformed JSON, whichever of the members
the schema allows: a request with a 400, a response with a 500.

Only a body of `application/json` or a `+json` type is checked against its schema. Of a request or response
body of any other declared type only the media type is checked, and the handler validates what the body
holds. A request body of such a type that is matched by a range, `type/*` or `*/*`, whose schema states a
rule is refused with a 415. A schema states no rule when it is absent, `true` or `{}`, or when it and
those its `$ref` leads to hold nothing but `"type": "string"`, `"format": "binary"`, `contentMediaType`,
`contentEncoding`, `title`, `description`, `example`, `examples`, `default`, `deprecated`, `readOnly`,
`writeOnly`, `$comment`, `externalDocs`, `xml` and `x-` extensions. Any other keyword is a rule.

A server decodes no request body. One sent with a `Content-Encoding` other than `identity`, whatever its
case, is refused with a 415, unless the operation declares `Content-Encoding` as a header parameter: the body
is then taken as it was sent. Without a body the header is ignored.

The number types of a language are its own. A whole number that the schema accepts and the type a handler
asks for cannot hold may be refused with a 400.

A number of a request is judged as it is written, then as a handler gets it. Where 64-bit floating point
rounds a number of a body or a parameter, the schema has to accept the value with the rounded numbers too:
`1e-400` is above an `exclusiveMinimum` of 0 and is refused, since it arrives as 0. A refusal then lists the
first error found in the rounded value. A number is not rounded when its value is the shortest decimal that
reads as the same 64-bit number, as that of `0.1`, `1.50` and `1e2` is, or the exact value of that number, as
that of `1152921504606846976` is. A reading of a parameter that is accepted only as written is not accepted,
and the next one is tried. A request with a number that is rounded so takes at most twice the work.

A refusal lists every error of the parameters, and one error of a body its schema refuses: the first one
found, after which nothing more of the body is judged. A value that breaks a keyword without subschemas, such
as `type`, `enum`, `required`, `maxLength` or `maxItems`, is refused before the subschemas beside that keyword
judge it or anything in it, so no `pattern` in them costs time on a string over the `maxLength`. Which error is
the first is otherwise the server's own.

A server lists at most 100 errors in a refusal, and the JSON Pointer of an error in a body has at most
1024 bytes: a longer one is that of the innermost enclosing value that fits. Which errors of more than
100 it lists is its own.

A request body checked against a schema nests at most 100 levels of arrays and objects: `[]` is one
level and `[{}]` two. A deeper one is refused with a 400 whose only error for the body has an empty
path, whatever else is wrong with the body.

The headers a document declares for a response, required ones included, are not checked, but for
`Content-Type`.

A JSON response body checked against a schema nests at most 1000 levels of arrays and objects, counted
in the same way. A deeper one is refused with a 500.

The work and memory of checking a body grow with its size times that of the schema, never exponentially
with its depth nor with the square of its size. A recursive schema can lead to one value through several
branches of `anyOf`, `oneOf` or `allOf` at every level, so a server judges a value by a schema once and
remembers the verdict. It compares the items of `uniqueItems` without comparing every pair, whatever the
items are.

A body nested within that bound is never refused for its size when it is valid, and has its error listed
when it is not.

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
| `invalid_document` | A document that is not valid OpenAPI 3.1, or has a response key other than `100` to `599`, `1XX` to `5XX` and `default`. |
| `duplicate_operation` | One method and path in two documents. |
| `dynamic_ref` | A use of `$dynamicRef`. |
| `external_ref` | A `$ref` that leaves its document. |
| `reserved_path` | A declaration of `/livez` or `/readyz`. |
| `invalid_schema` | A schema that does not compile. |
| `unsupported_style` | A parameter serialised in a way that is not converted, or with more than 16 arrays to try. |
| `unbounded_schema` | A string without a `maxLength`, an array without a `maxItems`, or names matched by `patternProperties` without a bound, in what a request sends. |
| `missing_handler` | A declared operation without a handler, with no `catchAll`. |
| `unknown_operation` | A handler naming no declared operation. |
| `duplicate_handler` | A second handler for one operation. |

The bounds are those of the schemas a request is judged by: the schemas of the declared parameters and of the
request bodies that are JSON, and those they lead to through `$ref`, `allOf`, `anyOf`, `oneOf`, `if`, `then`,
`else`, `dependentSchemas`, `prefixItems`, `items`, `contains`, `unevaluatedItems`, `properties`,
`patternProperties`, `additionalProperties`, `propertyNames` and `unevaluatedProperties`. The schemas of a
response are not checked, nor is `not`, in which a bound would let longer values pass.

- A schema whose `type` is or lists `string` needs a `maxLength`, and so does one with a `pattern`, whatever its
  `type`.
- One whose `type` is or lists `array` needs a `maxItems`, or `"items": false`. So does one without a `type` that
  has `items`, `prefixItems`, `contains`, `uniqueItems` or `unevaluatedItems`.
- One with a `patternProperties` that is not empty needs a `propertyNames` with a `maxLength`, an `enum` or a
  `const`. A server judges a name by `propertyNames` before it matches it by a pattern, and matches none that is
  refused.
- One with an `enum` or a `const` needs none of these.
- Only the keywords of the same schema object count: a bound beside a `$ref`, or in another branch of an
  `allOf`, does not bound the schema.

Under a media type range only JSON is judged, so its schema is checked where it states a rule. One that states
none takes bytes, and a bound would be a rule. A server can be configured to start without the bounds; no case
here does so.

## What these files leave to each language

Behaviour that JSON cannot express is tested by each server in its own language: that a refused
caller's body is not read, what is logged and that no value of a request or response is in it, that
part of a response is discarded when its handler fails, and how the server is put together in code.
The Go server covers these in the tests beside its sources, such as
`TestAuthorizerDecidesBeforeTheBodyIsRead`, `TestRefusedResponseIsLoggedOnceWithoutItsValue`,
`TestHeldResponseIsDiscarded`, `TestAPIServedDirectlyRefusesEverything`,
`TestSecuredOperationWithoutAPrincipalIsUnauthorized`, `TestListedUnauthenticatedPathsOpenNothing` and
`TestEachBuildStandsAlone`.
