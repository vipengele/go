// Package httpserver builds the *http.Server a service serves its API with: New returns a Builder
// of a server that wraps a handler in a fixed chain of hardening middleware with conservative
// timeouts and limits, and Build returns it, logging its warnings with the context given. Serve, or Builder.Serve, serves a server until a
// context ends and then drains it, as Serving describes; a server served by hand without TLS uses
// ListenAndServe or Serve, one built with TLS ListenAndServeTLS("", "") or ServeTLS(l, "", ""). Most
// of the middleware are exported for a server assembled by hand, as Assembling by hand describes. A
// program built on go.vipengele.org/host has its Host serve the server, as Running under a Host
// describes.
//
//	srv, err := httpserver.New(h).
//		Addr(":8080").
//		BearerTokenFunc(tok, securityctx.User("svc")).
//		UnauthenticatedPaths("/livez").
//		Build(ctx)
//
// Every Builder method returns the Builder, so calls chain. A method given a value it rejects, such
// as a nil logger, records the error and Build returns the first one; a nil handler is reported as
// ErrNilHandler.
//
// # Middleware order
//
// Build installs the middleware in one order, outermost first:
//
//	RequestID → Recover → Log → SecureHeaders → AllowHosts → AllowOrigins → CORS → RequireAuth → LimitBody → handler
//
// CORS is present only when Builder.CORS is called, and RequireAuth only when an authenticator is
// configured. Outside all of them a first step stores the error handler chain and the logger in
// the request context, which is how Reject finds them. The order is not configurable, and each
// position has a reason:
//
//   - RequestID is outermost of the middleware, so every later step, a panic's log record and a
//     refusal included, sees the ID, and Recover's header clear on a 500 cannot remove it: the ID
//     is kept and set again on the response. An inbound X-Request-Id is kept only when it is
//     1 to 128 characters of [A-Za-z0-9._-]; any other, or a repeated one, is replaced by 32 hex
//     digits from crypto/rand. RequestID(ctx) returns the ID from the request context, and
//     ProblemDetails and the log records carry it. RequestID also starts the request's execution
//     context node (go.vipengele.org/commons/execctx), closed when the request ends, a panic
//     included, and holds the ID as the node's request_id property. The node is a unit of work: it
//     holds the Correlation ID of a valid X-Correlation-Id and a new one otherwise, never that of
//     the server's base context. A valid X-Upstream-Id becomes the node's Remote parent and its
//     upstream_id property, and a valid X-Upstream-Service the property UpstreamServiceKey names.
//     A malformed, empty or repeated value of any of the three is ignored, never rejected. They
//     are accepted from any client without authentication, so they are labels for finding log
//     records, never a basis for access.
//   - Recover comes next, so a panic in any later middleware or in the handler is caught. It
//     logs the panic itself and answers a CodeInternal 500, so a panicking request is logged by
//     Recover, not by Log: the panic unwinds through Log without Log reaching its line.
//   - Log sits inside Recover and outside every rejection, so a request refused by a host,
//     origin or authentication check is logged with its status.
//   - SecureHeaders is outside the checks, so every response, rejections included, carries
//     the Cache-Control value of Builder.CacheControl, "no-store" unless replaced, and
//     "X-Content-Type-Options: nosniff". An empty value leaves Cache-Control to the handlers. A
//     refusal answered by Reject is "no-store" whatever the value. The value also covers successful
//     authenticated responses and the kit adds neither "private" nor "Vary", so a server that
//     authenticates keeps "no-store", uses a value containing "private", or passes an empty value
//     and sets Cache-Control and Vary itself; otherwise a shared cache may serve one user's
//     response to another.
//   - AllowHosts and AllowOrigins run before authentication: a request from a rebound host or a
//     foreign origin is refused before any credential is looked at.
//   - CORS sits behind AllowOrigins, so a request from an unlisted origin is refused with a 403
//     before it, and ahead of RequireAuth, so a preflight from a listed origin is answered 204
//     without credentials being looked at.
//   - LimitBody is innermost, so the body of a request refused earlier is never read and only an
//     authenticated request, or one that skips authentication, gets a body reader.
//
// # Assembling by hand
//
// Recover, Log, SecureHeaders, AllowHosts, AllowOrigins, RequireAuth and LimitBody are exported, for a
// server that needs another chain. The other steps are not, and a chain without them has no request ID,
// no execution context, no CORS headers, no error handlers but the built-in envelope, and no log record
// of a refusal, whose cause goes to the logger the first step stores.
//
// RequireAuth needs the execution context: without one it answers 500 to every request with valid
// credentials. Such a chain starts a unit of work for each request before RequireAuth, with
// execctx.NewUnitOfWork, or execctx.ContinueFrom for a request that carries a Correlation ID, and closes
// it when the request ends.
//
// # Authentication
//
// An Authenticator decides whether a request carries valid credentials: Authenticate returns the
// securityctx.Principal the request runs as, or an error that never contains a credential, and Challenge is the value of the
// WWW-Authenticate header sent with a rejection. Builder.Authenticator installs one, given as a
// factory that Build calls once per server with a Binding through which the authenticator
// configures that server; Static wraps an authenticator that needs nothing from it, and a factory
// that returns nil fails Build with ErrNilAuthenticator, and a nil pointer, map, slice, func or
// chan stored in the returned Authenticator counts as nil too. Builder.BearerTokenFunc installs
// BearerToken, which authenticates as the Principal it is given (an invalid one fails Build) and matches "Authorization: Bearer <token>", the
// scheme case-insensitively, against the token a func returns on every request, so a rotated
// token takes effect at once. The comparison is of SHA-256 digests in constant time, which
// reveals the content of neither token. Hashing each token takes time that follows its length, so
// the comparison does not hide the length of either: the length of the expected token is
// configuration, not a secret. An empty token, or a nil func, rejects every request.
//
// RequireAuth establishes a security context (securityctx.Establish) running as the Principal an
// authenticated request returns and hands the handler the request carrying it. securityctx.Principal
// is an interface an application may implement: the handler reads back the authenticator's own
// value, and a nil one, or one securityctx.Validate refuses, is answered 500. A Principal answers
// HasClaim, whose error means it cannot tell, not a refusal; those of securityctx.User and System
// have no claims. RequireAuth enforces no claim. The access record of
// Log and the panic record of Recover carry no security context, since RequireAuth sits inside both.
// It rejects a request the authenticator refuses with a CodeUnauthenticated 401 carrying
// the challenge. The error handler chain decides how it looks, so an authenticator whose factory
// registers a handler can answer a browser with a redirect. Authenticate runs before the body limit applies, so an authenticator that
// reads the body must bound the read itself, for example with http.MaxBytesReader.
//
// An authenticator that also implements UnauthenticatedResponder answers a refused request
// itself: RequireAuth first calls RespondUnauthenticated with the error, and the response it writes
// is the answer when it returns true. It returns false, having written nothing and set no header,
// to leave the request to the 401 above. RequireAuth finds the method by a type assertion on the
// Authenticator, so a wrapper that embeds the Authenticator interface hides it and must forward
// RespondUnauthenticated itself. A responder that writes a 401 sets WWW-Authenticate itself. Such an authenticator needs no factory: Static suffices.
// BearerToken does not implement it.
//
// The paths of Builder.UnauthenticatedPaths skip authentication, which is how a service exposes probes
// such as /livez. Only a request whose path is canonical can match one: its URL has no RawPath, so
// no escape such as "%2F" hides a slash, and its path is already rooted and clean. Such a path is
// matched as http.ServeMux matches a pattern: an entry without a trailing slash matches that path
// exactly, one with a trailing slash matches everything below it. Every other request is
// authenticated, so "/x/../livez" and "/x%2F..%2Flivez" need credentials whatever handler New is
// given, including one that routes on the raw path. Authentication runs before the handler, so
// an http.ServeMux never redirects such a path to "/livez" for a client without credentials; a
// probe requests the canonical path.
//
// A handler given to New that implements ServerConfigurer configures the server at Build:
// ConfigureServer is told whether the server authenticates and given its logger, and returns the
// http.Handler to serve, error handlers, and optionally an Unauthenticated predicate. With a
// predicate, the handler alone decides which requests skip authentication: the paths of
// Builder.UnauthenticatedPaths and Binding.UnauthenticatedPaths are ignored on that server, which
// Build logs as a warning when any are listed and the server authenticates, and the canonical-path
// rule does not apply. The predicate must match requests exactly as the handler routes them and
// return false when unsure, since one that matches differently opens a secured route. Without a
// predicate the paths work as above. The predicate is asked before any middleware inside the
// returned handler runs, so it must decide on the request as that middleware leaves it.
//
// Build finds the interface by a type assertion, so give New the ServerConfigurer itself: a wrapper
// without the method hides it, and the ServeHTTP of one that has it, by embedding or forwarding, is
// never called. A ServerConfigurer puts its middleware around the handler it returns.
//
// # Hosts and origins
//
// AllowHosts is the defence against DNS rebinding, which needs a hostname that a browser resolves
// to the server's address. The host "localhost" and every IP literal, IPv4 or bracketed IPv6,
// with any port, are therefore always allowed; a name has to be listed with Builder.AllowedHosts. A
// listed name without a port matches any port or none, one with a port matches only that port.
// Any other Host is answered 421 misdirected_request.
//
// AllowOrigins answers 403 forbidden_origin to a request whose Origin header is present and not
// listed by Builder.AllowedOrigins. A request with no Origin header, as a client that is not a browser
// sends, passes. A listed origin matches exactly, scheme and host case-insensitively and the port
// exactly; the opaque origin "null" never matches. Without Builder.CORS no CORS header is written:
// an allowed cross-origin request is served, and the browser withholds the response from the page.
//
// Builder.CORS opts in to CORS for the origins of Builder.AllowedOrigins. A response to a request
// from a listed origin carries "Access-Control-Allow-Origin" with that origin, never "*", and
// "Vary: Origin"; a preflight from a listed origin is answered 204 with only the methods and
// headers of CORSOptions granted. Build fails when AllowedOrigins lists no origin or lists "*", or
// when CORSOptions.Methods is empty.
//
// # TLS
//
// Builder.TLS sets the TLSConfig of the server to a clone of the configuration given, with MinVersion
// raised to TLS 1.2 when lower. The method that serves the server decides whether it speaks TLS:
// ServeTLS and ListenAndServeTLS always do, taking the certificate from the TLSConfig when their
// file arguments are empty, while Serve and ListenAndServe serve plain HTTP even when TLSConfig is
// set. Build does not check that the configuration holds a certificate (Certificates,
// GetCertificate or GetConfigForClient); without one, ServeTLS fails.
//
// Build logs a warning when the address of Builder.Addr is reachable beyond loopback and there is
// no Builder.TLS; CheckListener makes the same check on the address a bound listener reports. Both are
// skipped whenever TLSConfig is set, so a server built with TLS and served with Serve or
// ListenAndServe is plaintext with no warning.
//
// # Errors
//
// Every refusal is a Rejection: a Status, a Code, a Message for the caller, an Err that is the
// cause and never rendered, the Header the raiser requires, and Errors, a FieldError for each value
// of the request that is at fault. A Message, a FieldError's included, is shown to the client. The middleware raise CodeInternal
// (500), CodeUnauthenticated (401, "unauthorized"), CodeHostNotAllowed (421) and
// CodeOriginNotAllowed (403); DecodeJSON returns a *RequestError whose Rejection method names
// CodeUnsupportedMediaType (415), CodeBodyTooLarge (413) or CodeBadRequest (400). Reject answers
// a Rejection through the chain; the middleware call it, and so can any code that has the request.
//
// Handler adapts a func(w, r) error to an http.Handler. A returned *Rejection is answered as it
// is, a *RequestError as the Rejection it names, an *http.MaxBytesError as a 413 body_too_large
// and any other error as a generic 500 internal_error whose text is logged and never written. The
// Err of a returned Rejection with a 5xx Status is logged too. The headers the handler set are
// dropped from an error response, and those set before it ran stay. A handler that has already
// written part of the response gets a log line and nothing more.
//
// The chain is the ErrorHandlers given to Builder.ErrorHandler, returned by a ServerConfigurer, or
// given to Binding.ErrorHandler by an authenticator's factory, sorted by Order, lower first and ties
// in that sequence, then by registration. The first whose Handles returns true fills a Response with
// Status, Header and Body, and Reject writes it. The built-in envelope handler, at OrderDefault,
// is last and handles everything, so the chain always answers: the JSON envelope
// {"schema":1,"error":{"code":"...","message":"..."}}, written by envelope.Write. An
// authenticator's handlers use OrderAuthenticator, ahead of an application's, which use any
// order such as 0; ProblemDetails is at OrderProblemDetails and handles everything, so it
// answers every rejection no earlier handler took and makes a 401 problem details.
//
// A handler is given a copy of the Rejection and never the real writer. After Handle returns
// the kit sets "Cache-Control: no-store" and "X-Content-Type-Options: nosniff" and, unless the
// status is a 3xx, the headers the Rejection's Header requires over the handler's, so no
// handler drops the WWW-Authenticate challenge of a 401. A final status outside 200 to 599 is
// replaced by the Rejection's, and a panic in a handler is logged and answered by the built-in
// handler.
//
// ProblemDetails writes application/problem+json with type "about:blank", title, status,
// detail, instance (the request path), code, request_id when the request has one, and errors, each
// with in, path and message, when the Rejection has any. The built-in envelope carries no field
// errors.
//
// # Serving
//
// Serve binds srv.Addr, ":http" when it is empty, serves srv until its context ends and then
// drains it: Shutdown stops accepting and lets requests in flight finish within a grace period,
// and, when the grace ends first, the listener and every connection the server accepted are closed,
// even while a hook such as ConnContext blocks the accept loop. A connection a handler hijacks, such
// as a WebSocket or another upgrade, belongs to the handler, which watches its request context,
// cancelled once the drain ends, or closes the connection itself. ServeListener
// does the same on a listener the caller bound, such as a socket-activated one. ServeListener and
// StartListener do not call CheckListener, so a caller serving plain HTTP on a listener it bound
// calls CheckListener(ctx, srv, l, logger) first. Builder.Serve is Build then Serve, and returns a Build
// error before binding anything. On a hosted builder it is an error.
//
//	err := httpserver.New(h).Addr(":8080").Serve(ctx, 10*time.Second)
//
// Serve returns nil after a drain within the grace, an error matching ErrDrainTimeout when the
// grace ended and the server was closed, and the error the server stopped with when it stopped
// before the context ended; the connections of such an early exit are drained within the grace too.
// Any other error of the drain is returned without ErrDrainTimeout. When the grace runs out, Serve
// returns at once and the server's own Serve may still be running in the background, held by a
// hook such as ConnContext. Nothing subscribes to a signal: the caller cancels the context, from
// signal.NotifyContext or its own shutdown.
//
// Start and StartListener return once the server is serving, with a Running whose Done closes when
// it exits, whose Err says why, and whose Stop drains it within a context. A failure to bind is a
// start failure. A server with a TLSConfig is served with ServeTLS and one without with Serve, and
// a TLSConfig with no Certificates, GetCertificate or GetConfigForClient is ErrNoCertificate before
// anything is bound or served. srv.BaseContext is replaced by one that carries the start
// context's values but not its cancellation, so handlers outlive it, nor its security context, so
// a principal established in it, such as a daemon's system principal, reaches no request; it is
// cancelled once the drain ends. A server the caller serves with its own srv.Serve, not through
// Start or StartListener, uses the caller's BaseContext, which is the caller's to keep free of a
// security context. srv.ConnState is wrapped to track the server's connections. srv belongs to the
// Running until Done closes. http.ErrServerClosed, or net.ErrClosed from the listener Stop closes,
// is a clean exit once Stop has begun; a server closed by anything else reports it, but only when
// Serve returned before Stop began, since a Shutdown or Close that races a Stop reads as a clean
// exit. A panic in Serve is recovered into a *PanicError carrying the value and the stack, which is
// the Running's error.
//
// # Running under a Host
//
// NewService and NewListenerService make a server a host.Service, served and drained as Start and
// Running.Stop describe, with Order DefaultHTTPOrder and the name "http" unless WithName names it.
// Builder.HostedBy has Build add that Service to a Host itself, and has the server log to the
// Host's logger unless Builder.Logger is given. Build inside a Configure step, which Run calls
// after the logging step, so that the logger is the configured one. The application reads its
// configuration with host.Config and passes the values to the Builder.
//
//	h.Configure(func(h *host.Host) error {
//		_, err := httpserver.New(mux).HostedBy(h).Addr(":8080").Build(ctx)
//		return err
//	})
//	err := h.Run(ctx)
//
// The Host's one grace period bounds the drain, shared with its other members. A hosted builder is
// built once per Host: a second server, or a server in a host.Group, is built without HostedBy and
// added with NewService, under a name of its own.
//
// # A standalone service
//
// A service that is not a daemon mounts the probes of the go.vipengele.org/httpserver/health
// package on its mux, next to its API, and serves the built server until its context ends:
// health.New returns a Health, Add registers a named check as liveness, readiness or both, and
// Handler serves /livez, /readyz and /status. /livez and /readyz are the only paths to list in
// Builder.UnauthenticatedPaths: an entry without a trailing slash matches only that path, and one
// with it opens every path below it, so no prefix is listed for the health handler. /status carries each check's raw
// error text and the update state (versions, channel, failure reason), so it stays behind the
// Authenticator, or is served only on a loopback or admin listener.
//
//	mux := http.NewServeMux()
//	mux.Handle("GET /orders/{id}", httpserver.Handler(getOrder))
//	checks := health.New()
//	_ = checks.Add("db", pingDB, health.Readiness)
//	mux.Handle("/", checks.Handler())
//	err := httpserver.New(mux).Addr(":8080").Logger(logger).
//		ErrorHandler(httpserver.ProblemDetails()).
//		BearerTokenFunc(token, securityctx.User("svc")).UnauthenticatedPaths("/livez", "/readyz").
//		Serve(ctx, 30*time.Second)
//
// # Timeouts
//
// The server has ReadHeaderTimeout DefaultReadHeaderTimeout, ReadTimeout DefaultReadTimeout,
// WriteTimeout DefaultWriteTimeout and IdleTimeout DefaultIdleTimeout, a header limit of
// DefaultMaxHeaderBytes and a body limit of DefaultMaxBodyBytes. Builder.Timeouts and
// Builder.MaxBodyBytes change them. A handler that streams a response for longer than the WriteTimeout needs a longer
// one from Builder.Timeouts, or a deadline of its own per request with
// http.ResponseController.SetWriteDeadline.
package httpserver
