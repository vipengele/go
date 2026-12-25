// Package openapi serves the operations of OpenAPI 3.1 documents through httpserver and refuses
// everything else.
//
// A Controller lists its Operations, each a method and a path of a document with a typed Handler or,
// through Raw, any http.Handler:
//
//	api := openapi.New(document)
//	api.Controller(&Pets{store}).Health(checks)
//	srv, err := httpserver.New(api).Authenticator(auth).Build(ctx)
//
// Give the API itself to httpserver.New, not a wrapper of it: Build configures the server through it.
// Served any other way, it answers every request 500.
//
// # Start-up
//
// The documents are JSON and bundled: a $ref that leaves its document is refused. Build fails with one
// *ProblemsError, found with errors.As, that lists every problem of the documents, their schemas and the
// handlers together. The schemas and handlers of a document that breaks the rules of OpenAPI are judged
// once it is valid. Every declared operation needs a handler, or API.CatchAll, and every handler a
// declared operation.
//
// # Requests
//
// Everything is denied unless a document declares it. Only an operation without security, and the
// health probes /livez and /readyz, are served without credentials, whatever UnauthenticatedPaths
// lists. On a server that authenticates, an unknown path or method is therefore a 401 to a caller without
// credentials, and a 404 or 405 to one with them. A secured operation on a server without an
// authenticator fails Build.
//
// The Principal is asked for the scopes of the operation, with securityctx.ScopeClaim, before the body
// is read. It needs all scopes of any one alternative, or else the answer is a 403. Which security scheme
// the credentials belong to is not checked, so an alternative without scopes, {} or the {"key":[]} of an
// API key, admits every authenticated caller, whatever scopes the alternatives beside it ask for. An error
// from HasClaim is a 500. The parameters and the body are then checked, and a request the document does not allow never
// reaches a handler, but for what a body that is not JSON holds, as said below. Its 400 lists at most
// 100 errors, those of the parameters first and those of the body ordered by path, token by token. The
// JSON Pointer of a body error has at most 1024 bytes: a longer one names the innermost
// enclosing value that fits. A JSON body with a schema nests at most 100 levels of
// arrays and objects, [] being one level and [{}] two: a deeper one is refused with one error, with an
// empty path, and is not validated. A valid body within the depth bound is never refused for its size, and
// an invalid one has its errors listed at any size. The work of either grows with the size of the body times
// that of the schema, however many branches of a recursive schema lead to one value. A JSON body
// in which an object repeats a name is refused as invalid JSON.
//
// A query parameter that is not declared is refused. One in which a security scheme of the operation
// carries its API key is declared by that scheme: it is accepted unchecked, for the authenticator to read
// from the URL, and is not in Request.Query.
//
// Only a body of application/json or a +json type is checked against its schema. Of a body of any other
// declared type, a form or text included, only the media type is checked: its schema is not applied, and
// the handler must validate the body. Where such a type is matched by a range, type/* or */*, whose
// schema states a rule, the body is refused with a 415. A schema of only annotations, "type": "string",
// "format": "binary", contentMediaType and contentEncoding, itself or through $ref, states none.
//
// # Responses
//
// Every response is checked against the document, those a raw handler writes included. Of one that is
// neither application/json nor a +json type, only the status and the media type are checked: whatever its
// schema states, the handler answers for the body. A response the document does not allow is answered
// 500, and the log names the operation, the rule broken and where the
// document states it, never anything of the response, its property names included. A JSON response in
// which an object repeats a name is refused as invalid JSON. A JSON response checked against a schema
// nests at most 1000 levels of arrays and objects, [] being one level and [{}] two: a deeper one is
// refused. The headers a response declares, required ones included, are not checked, but for Content-Type:
// the handler answers for them. The error a Handler returns is answered as httpserver.Handler answers it,
// as problem details, and is not checked.
//
// An operation declared as HEAD needs no body, whatever content the document lists for its response:
// the status and the Content-Type are checked, and a body only when the handler writes one. Where a
// GET operation serves HEAD, the body its handler writes is checked as for GET.
package openapi
