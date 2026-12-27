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
// (WithFilter), an Engine (WithEngine), the two size caps (WithMaxResponseBytes,
// WithMaxResponseErrorBytes), a logger (WithLogger) and what it logs (WithLogConfig, WithLogging). With returns a changed copy that shares the Engine and leaves the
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
// Client.RoundTrip sends a request the caller built, through the same chain, and returns the
// response with its body unread, as a Transport does. It applies no default header or size cap,
// returns no status error, and seeds no attributes. The base URL does not resolve or alter the
// request, but an OAuth2 Filter in the chain binds its origin to it, and it replaces a base URL
// inherited from an enclosing Client. A timeout or bulkhead Filter holds its deadline or its place
// until the response body is closed, so on a streamed response it applies for as long as the
// stream is open. The body of a 101 Switching Protocols response, the upgraded connection, is
// closed when the request's context ends.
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
// # Logging
//
// Every Client writes one record for each call that reaches its chain, to the logger of WithLogger,
// logging.Default() without it. The message is "http request", or "http request not sent" when no
// request reached the Engine. The http group holds method, host, path, query and status when there is one,
// elapsed and sends, the number of requests the Filters handed to the Engine;
// downstream_request_id holds the response's X-Request-Id and err the error. The level is Error for
// a status of 500 or above, a configuration error, a refused token request or a token endpoint's
// 5xx; Info for any other response and for a cancelled call; Warn for any other failure. A call a
// terminal refuses before the chain, for a bad URL, a Host header or a method or body that fails to
// build a request, writes no record.
//
// The record and the text of err name the URL of the request as it is, query included: a URL is
// assumed to carry nothing private, so a credential goes in a header or a body.
// WithLogger(logging.Discard()) writes no records.
//
// WithLogConfig, or WithLogging, adds the headers and bodies of the request and the response (see
// LogConfig). The logger's rules alone decide what is redacted: a logger with no rules, as
// logging.Default() is unless the slog default redacts, writes them as given, credentials and
// personal data included.
//
// With response bodies logged the record is written when the response body is closed, so a response
// whose body is never closed gets no record. An error, a 101 Switching Protocols response and a
// response without a body are recorded at once.
//
// The token request of ClientCredentials goes through the source's own Transport, not the Client's
// chain, and is not logged unless that Transport is a Client, given to
// WithClientCredentialsTransport. The client secret is in its headers or its body.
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
// # Resilience Filters
//
// Five Filters apply the policies of go.vipengele.org/resilience, each at an order that fixes its
// place in the chain, the lower outermost: RetryFilter (OrderRetry, 1000), CircuitBreakerFilter
// (OrderCircuitBreaker, 1100), RateLimiterFilter (OrderRateLimiter, 1200), TimeoutFilter
// (OrderTimeout, 1300) and BulkheadFilter (OrderBulkhead, 1400). Each takes a policy, and its
// ...By form takes a resilience.PolicySet and a namer that picks the policy for each request.
// WithPolicySet adds a Filter for every kind a set holds under one name; WithPolicySetBy adds the
// By forms of the kinds it is given. A Filter an option cannot make is reported by New and With as
// a *ConfigError.
//
// A Filter of a direct constructor is named "<policy>/<kind>", as a set names its policies, so
// policies of different kinds sharing a name each keep their Filter, and two Filters of one kind on
// one policy name replace each other. The By forms are named after their kind. A namer that
// returns unbounded values, such as a full URL, makes the set create and keep a policy for each; it
// names a host or a service.
//
// The retry Filter sends a failed attempt again, a transport error or a status of 5xx, 408 or 429,
// when the method is GET, HEAD, OPTIONS, TRACE, PUT or DELETE, or the request carries an
// Idempotency-Key header or the Idempotent attribute set to true, and its body is absent or
// replayable. A request declaring trailers is sent once: its body writes the trailer values to
// the request's Trailer map as it ends, which a further attempt would read. A refusal of a policy
// and a configuration error are never retried, nor is a redirect a RedirectPolicy refuses
// (RedirectHostError, RedirectSchemeError, RedirectBodyError or RedirectLimitError). The wait is the response's Retry-After, in seconds
// or as an HTTP date, and a response asking for more than the ceiling, 30 seconds by default
// (WithRetryAfterCeiling), is not retried. When the attempts run out the last response is returned,
// so the terminals report its status. The Attempts attribute holds the number of attempts made, and
// CircuitState the state of the circuit the breaker consulted.
//
// WithRetryClassifier lets the caller decide for each attempt, except one the retry policy ended,
// such as by a timeout composed into it, in place of the rules on the status, the method and
// Retry-After: RetryAfter, RetryWithBackoff or DoNotRetry. A policy set option builds
// its retry Filter with no options, so a caller who wants a classifier adds the Filter with
// WithFilter after that option, which replaces the set's Filter of the same name. For
// WithPolicySet(set, name) it is RetryFilter on the policy resilience.Get[resilience.RetryConfig]
// returns for name, named "<name>/retry"; for WithPolicySetBy it is RetryFilterBy, named "retry".
//
// The timeout and bulkhead Filters hold their deadline and their place for as long as the response
// body is open: both are released when the body is closed, or at once when the send fails or the
// response has no body to close.
//
// # Execution context
//
// New installs the execution-context Filter (OrderExecutionContext, 150), between observability
// and auth and outside the retry Filter. It sends the request context's Correlation ID in
// X-Correlation-Id, the ID of its execution-context node in X-Upstream-Id and the node's service
// name in X-Upstream-Service, each replacing a value the caller set, so every attempt of a retried
// request carries the same values. A header the context has no value for is not sent, a value the
// caller set being removed: a context with no Correlation ID still sends the node's ID and service
// name. A Client derived with With keeps the Filter; a Filter added under the name
// "execution-context" replaces it, and a Filter of another name on order 150 makes New return a
// *DuplicateOrderError.
//
// The headers go to every authority the request reaches, a redirect to another authority
// included, whatever the Engine's redirect policy: a third party can find the Correlation ID in its
// logs on purpose, and the headers carry no credential.
//
// # Auth Filter
//
// OAuth2 returns the auth Filter (OrderAuth, 200), which sends each request with an OAuth2 bearer
// token. A TokenSource obtains the token: ClientCredentials is one, for the client credentials
// grant. A TokenStore keeps it between requests: NewMemoryTokenStore is the default, and
// WithOAuth2Store sets another. The Filter replaces a token shortly before it expires, and one call
// of the source serves every request that needs a token at once.
//
// A Filter holds one credential identity: its store, its refresh in progress and its latest
// refreshed token are shared by every request through it, whatever the request's context holds.
// Context values reach the source and the store for cancellation and tracing only and must not
// select credentials. A caller with several identities builds one Filter, and one Client, per
// identity.
//
// The token goes only to the bound origin, the scheme, host and port that WithOAuth2BoundOrigin
// names, else those of the Client's base URL, fixed by the first request through the Filter. A
// request to any other origin is sent with no token. A Filter serves one origin.
//
// A 401 from the bound origin refreshes the token and sends the request once more, only when its
// body is absent or replayable; otherwise the 401 is returned as it is.
//
// The Filter sees one request and one response: a redirect is followed by the Engine beneath it, so
// the Filter never sees a hop, and the token is not sent along by the Filter itself. The default
// Engine's redirect policy (RedirectPolicy) deletes credentials, Authorization included, from a
// redirect to another authority. A caller's own rule, given to NewEngineWithRedirects or set as the
// CheckRedirect of a NewClientEngine client, replaces the default one whole, and removes them only
// when it ends by calling RedirectPolicy.CheckRedirect. A NewClientEngine client with no
// CheckRedirect follows net/http's own rule.
//
// A failed token request is a *TokenRefusedError when the token endpoint refuses it with a 400 or
// a 401, and a *TokenEndpointError for any other failure. Neither carries the client secret or a
// token.
//
// # Request bodies
//
// A body is replayable, so that a redirect or a retrying Filter can send it again. BodyJSON encodes
// a value, BodyBytes takes a byte slice and Body takes a function that opens the body anew for each
// send, with the content type. No body method takes an io.Reader, which can be read once.
package httpclient
