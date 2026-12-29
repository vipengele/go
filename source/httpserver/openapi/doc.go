// Package openapi serves the operations of OpenAPI 3.1 documents through httpserver and refuses
// everything else.
//
// A Controller lists its Operations, each a method and a path of a document with a typed Handler or,
// through Raw, any http.Handler:
//
//	api := openapi.New(document)
//	api.Controller(&Pets{store}).Authorizer(rules).Health(checks)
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
// The schemas of the parameters and of the JSON request bodies have to bound what a caller sends: a schema
// with the type string or a pattern needs a maxLength, one with the type array or a keyword for its items
// needs a maxItems, and one with patternProperties needs a propertyNames that states a maxLength. An enum or a
// const bounds a schema too, and so does items: false an array. API.AllowUnboundedSchemas serves documents
// without these bounds.
//
// # Requests
//
// Everything is denied unless a document declares it. Only an operation without security, and the
// health probes /livez and /readyz, are served without credentials, whatever UnauthenticatedPaths
// lists. On a server that authenticates, an unknown path or method is therefore a 401 to a caller without
// credentials, and a 404 or 405 to one with them.
//
// The Authorizer the application gives the API decides whether the authenticated caller may run a secured
// operation, before the parameters and the body are read. It is given the caller and the Declaration of
// the operation with its security: which schemes, scopes or other rules count is its decision alone, and
// a refusal is a 403. Every request to a secured operation is a 401 on a server that has no authenticator
// or no Authorizer.
//
// The parameters and the body are then checked, and a request the document does not allow never
// reaches a handler, but for what a body that is not JSON holds, as said below. Its 400 lists at most
// 100 errors: one for each parameter that is wrong, then the first thing found wrong with the body. The
// JSON Pointer of a body error has at most 1024 bytes: a longer one names the innermost
// enclosing value that fits. A JSON body with a schema nests at most 100 levels of
// arrays and objects, [] being one level and [{}] two: a deeper one is refused with one error, with an
// empty path, and is not validated. A valid body within the depth bound is never refused for its size. The
// work of judging one grows with the size of the body times that of the schema, however many branches of a
// recursive schema lead to one value. A JSON body in which an object repeats a name is refused as invalid
// JSON.
//
// An array parameter with more items than its schema allows is refused before any item is judged. A number
// that a float64 rounds has to match its schema both as sent and as rounded: 1e-400 is above 0 and reaches a
// handler as 0. This holds for every number of a JSON body, whatever type the handler decodes it into, and for
// a parameter handed over as a float64. One handed over as an int64 is exact and is judged as sent.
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
// No body is decoded. One with a Content-Encoding other than identity is refused with a 415, unless the
// operation declares that header as a parameter: the handler then gets the body as it was sent.
//
// The body of a request to an operation has to arrive within DefaultBodyTimeout, or the server's Read
// timeout where that is shorter, unless API.BodyTimeout says otherwise: a later one is a 408 with the code
// request_timeout. The time runs from the first read, by the server for a JSON body and by the handler for
// any other. It takes the place of the Read timeout and of a read deadline set before that read, and the
// server's Write timeout counts from the end of the body, in place of a write deadline set before it. A
// handler that returns the error of the read, or one that wraps it, is answered the 408.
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
//
// # Mock cases
//
// A mock case is a written answer for one operation, with the values of the request it is for. LoadCases
// reads cases from the files of an fs.FS and checks them against the documents, the same ones New is
// given. Cases.Answer is the handler for CatchAll, so an operation with a handler of its own keeps it:
//
//	cases, err := openapi.LoadCases(ctx, os.DirFS("cases"), document)
//	...
//	api := openapi.New(document).CatchAll(cases.Answer)
//
// Cases.Func has code answer one operation in place of its cases, and Cases.WithoutGeneral lists the
// operations that have neither such a function nor a general case.
//
// Every .yaml and .yml file, at any depth, is one list of cases. A file or directory whose name begins
// with a dot is not read, so a volume mounted from a Kubernetes ConfigMap or Secret gives each case once.
// A symbolic link to a directory is followed, which is how such a volume holds a subdirectory, but one
// met inside a linked directory is a problem. A file of cases is written as:
//
//	# cases/pets.yaml
//	- operation: getPet          # the operationId
//	  response:                  # no request: the general case of the operation
//	    body: {name: Any pet}
//	- operation: getPet
//	  request:
//	    path: {id: 1}
//	    query: {tag: [dog, old]}
//	  response:
//	    status: 200              # 200 when left out
//	    headers: {Cache-Control: no-cache}
//	    body: {name: Rex}
//
// A request names path, query and body values, each optional. An unknown or repeated key, a merge key
// (<<) and a second YAML document in a file are refused. Values are taken as written: a date stays text,
// null is a value, and numbers must be written as JSON writes them. The Content-Type can be left out when
// the response declares one media type, or application/json among several, and that choice is not a range.
// A body of a JSON type is written as YAML and sent as JSON; of any other type it is text, sent as it is.
//
// A case fits a request that holds every value it names; of those that fit, the one naming the most values
// answers, and of equals the one read first. Query lists fit in any order, path lists only in theirs. A
// body is named member by member, at every depth, and any other value in it, a list included, is equal as
// JSON. A request that no case fits is answered 501 as problem details with the code "no_mock_case",
// naming the operation.
//
// An answer with status 200 of a case or a function, to an operation declared as GET whose response names
// an ETag header, gets one from the bytes of its body, unless it set its own. A request whose
// If-None-Match holds the tag is answered 304, where the operation declares that header and a 304.
//
// A wrong case fails LoadCases, whose error lists the problems of all the cases, so a test can call it
// alone. A case that is not written as one is checked against the documents only once it is.
//
// The limits of what a case can say: it cannot say that a value must be absent, nor name a header or a
// cookie. A body member can be named only when the schema names it, so a free-form object, one with a
// boolean additionalProperties or no schema, has no member a case can name. A boolean unevaluatedProperties
// names nothing either, nor does {}, which is the same as true. Any other unevaluatedProperties names every
// member that the properties, patternProperties and additionalProperties beside it leave, so a misspelt name
// there is not noticed, even where another schema, such as one of an allOf, always evaluates the member.
// What the schema of a not names counts as named. Each named value of a body is judged alone, by the schemas
// that apply to it and the type each object around it must have. Members that no single request can hold
// together are not noticed, such as members of two different oneOf branches.
// Nor is a value that is impossible only
//   - through another rule on the object around it, such as const, enum, required, propertyNames or
//     maxProperties, or a rule on another of its members;
//   - because a schema always accepts the object: that of a not, a second branch of a oneOf, or an if, whose
//     else then never applies;
//   - because a schema leads back to itself without going into a member, which makes it refuse every value.
//
// Nor are a header whose name HTTP does not allow, or a Content-Length that is not that of the body.
//
// The bounds of a request body, on how deeply it is nested and how large its numbers are, hold for that of a
// case whatever its media type, while the server applies them only where the type has a schema.
package openapi
