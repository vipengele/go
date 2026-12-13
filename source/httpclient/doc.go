// Package httpclient is an HTTP client that sends each request through a chain of Filters to an
// Engine.
//
// A Transport takes one request and returns one response: RoundTrip(*http.Request)
// (*http.Response, error). An Engine is the innermost Transport, which owns the connections and
// speaks the wire protocol. A Filter is a Transport that holds another Transport and adds behaviour
// to each request and response. An http.RoundTripper is already a Transport, with no adapter.
//
// # Client
//
// New builds a Client from options: a base URL (WithBaseURL), default headers (WithHeader), Filters
// (WithFilter), an Engine (WithEngine) and the two size caps (WithMaxResponseBytes,
// WithMaxResponseErrorBytes). With returns a changed copy that shares the Engine and leaves the
// original unchanged.
//
// # Request
//
// Get, Post, Put, Patch, Delete and Request return a Request, which Header, Query, the body methods,
// Attr and the cap methods each change by returning a new Request. Nothing is sent until a terminal
// runs, and a Request is never modified, so the same Request can be sent again.
//
// # Terminals
//
// A terminal is the method that sends a Request: JSON, Text, Do or Response. Each sends the Request
// once, through the Client's chain. JSON decodes one JSON value from the response body, Text returns
// the body as a string, and Do discards it.
//
// JSON, Text and Do own the response: they read it and close its body. On a status of 400 or above
// each returns a status error, a *StatusError, which carries a copy of the response holding at most
// the error-body cap of the body, 64 KiB by default. Response returns the response with its body
// unread, for the caller to read and close, and never returns a status error: a status of 400 or
// above is the caller's to inspect, and its body streams under the response cap. An error from the
// chain comes back as it is, with nothing read.
//
// JSON, Text and Do refuse a 101 Switching Protocols response with an error and close its body
// unread: its body is the upgraded connection, whose reads the context passed to the terminal does
// not bound. Response returns it, with the connection as its body, and closes the connection when
// the context ends, so a read of it fails at the context's deadline rather than blocking on a silent
// peer. The body keeps the connection's write side, Write and CloseWrite included, so a caller can
// half-close it, when the Engine's body has them: a client with a nonzero Timeout wraps every body in
// a timer body exposing only Read and Close, so a caller who upgrades uses a client without Timeout.
//
// # Deadlines
//
// The client sets no overall deadline, and the default Engine has no timeout: a stalled upstream
// blocks a terminal, a body read included, until the connection fails. The deadline of the context
// passed to a terminal bounds the whole exchange, the response body reads included except over an
// HTTP/2 connection whose writer is stalled (below), so a caller that needs bounded latency sets one
// with context.WithTimeout. For the upgraded connection of a 101
// Switching Protocols, which net/http no longer ties to the context, Response closes the connection
// when the context ends, and a client's Timeout does not bound it. Over TLS the close first sends a
// close_notify alert, which can delay the close, and the failure of a blocked read, by up to the 5
// seconds crypto/tls allows when the peer has stopped reading.
//
// Closing an HTTP/2 response body that still holds unread data, which statusError does at the
// size cap and Response does when it closes a body, first takes the connection's write lock to
// return flow control for those bytes, and only then looks at the context. A read of an HTTP/2
// response body that returns flow control also takes the connection's write lock before it looks at
// the context. Against a connection whose writer is stalled both a read and a close can block past
// the context's deadline, and the client adds no timeout of its own to bound either.
//
// # Size caps
//
// Every response body the client returns is capped at MaxResponseBytes, 10 MiB by default, and a
// body that turns out longer than the cap fails its read with a *ResponseTooLargeError. For a status
// below 400, a Content-Length above the cap is refused before the body is read, with the same error, unless the response carries no body: the
// answer to a HEAD request, or a status of 204 or 304, is returned whatever its Content-Length.
// Response on a status of 400 or above refuses nothing and returns no error: the body streams under
// the cap. The body a *StatusError carries is held to the error-body cap instead. The Client's caps
// are the defaults of each Request, which MaxResponseBytes and MaxResponseErrorBytes override. A cap
// bounds the bytes delivered to the caller; a terminal closes the body without reading the rest, and
// the default Engine's transport may read and discard a bounded remainder on close to reuse the
// connection.
//
// # Request bodies
//
// A body is replayable, so that a redirect or a retrying Filter can send it again. BodyJSON encodes
// a value, BodyBytes takes a byte slice and Body takes a function that opens the body anew for each
// send, with the content type. No body method takes an io.Reader, which can be read once.
package httpclient
