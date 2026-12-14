// Package httpserver builds the *http.Server a service serves its API with: New returns a Builder
// of a server that wraps a handler in a fixed chain of hardening middleware with conservative
// timeouts and limits, and Build returns it, leaving the serving to the caller: a server built
// without TLS is served with ListenAndServe or Serve, one built with TLS with
// ListenAndServeTLS("", "") or ServeTLS(l, "", ""). The middleware are exported for a server
// assembled by hand.
//
//	srv, err := httpserver.New(h).
//		Addr(":8080").
//		BearerTokenFunc(tok).
//		UnauthenticatedPaths("/livez").
//		Build()
//
// Every Builder method returns the Builder, so calls chain. A method given a value it rejects, such
// as a nil logger, records the error and Build returns the first one; a nil handler is reported as
// ErrNilHandler.
//
// # Middleware order
//
// Build installs the middleware in one order, outermost first:
//
//	Recover → Log → SecureHeaders → AllowHosts → AllowOrigins → RequireAuth → LimitBody → handler
//
// RequireAuth is present only when an authenticator is configured. The order is not configurable,
// and each position has a reason:
//
//   - Recover is outermost, so a panic in any other middleware or in the handler is caught. It
//     logs the panic itself and answers 500 internal_error, so a panicking request is logged by
//     Recover, not by Log: the panic unwinds through Log without Log reaching its line.
//   - Log sits inside Recover and outside every rejection, so a request refused by a host,
//     origin or authentication check is logged with its status.
//   - SecureHeaders is outside the checks, so every response, rejections included, carries
//     "Cache-Control: no-store" and "X-Content-Type-Options: nosniff".
//   - AllowHosts and AllowOrigins run before authentication: a request from a rebound host or a
//     foreign origin is refused before any credential is looked at.
//   - LimitBody is innermost, so the body of a request refused earlier is never read and only an
//     authenticated request, or one for an unauthenticated path, gets a body reader.
//
// # Authentication
//
// An Authenticator decides whether a request carries valid credentials: Authenticate returns nil
// or an error that never contains a credential, and Challenge is the value of the
// WWW-Authenticate header sent with a rejection. Builder.Authenticator installs one, given as a
// factory that Build calls once per server with a Binding through which the authenticator
// configures that server; Static wraps an authenticator that needs nothing from it, and a factory
// that returns nil fails Build with ErrNilAuthenticator, and a nil pointer, map, slice, func or
// chan stored in the returned Authenticator counts as nil too. Builder.BearerTokenFunc installs
// BearerToken, which matches "Authorization: Bearer <token>", the
// scheme case-insensitively, against the token a func returns on every request, so a rotated
// token takes effect at once. The comparison is of SHA-256 digests in constant time, which
// reveals the content of neither token. Hashing each token takes time that follows its length, so
// the comparison does not hide the length of either: the length of the expected token is
// configuration, not a secret. An empty token, or a nil func, rejects every request.
//
// RequireAuth answers 401 unauthorized with the challenge to a request the authenticator rejects,
// always in that form whatever the scheme: an authenticator cannot answer a request in another
// form, a redirect say. Authenticate runs before the body limit applies, so an authenticator that
// reads the body must bound the read itself, for example with http.MaxBytesReader.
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
// exactly; the opaque origin "null" never matches. No CORS header is written: an allowed
// cross-origin request is served, and the browser withholds the response from the page.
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
// Error answers with a status and the JSON envelope
// {"schema":1,"error":{"code":"...","message":"..."}}, written by envelope.Write, with
// "Cache-Control: no-store" and "X-Content-Type-Options: nosniff". The middleware use the codes
// internal_error (500), unauthorized (401), misdirected_request (421) and forbidden_origin (403).
//
// DecodeJSON decodes a request body into a value and rejects a wrong media type, an unknown
// field, trailing data and a body past the limit. Each failure is a *RequestError that names the
// status and code to answer: unsupported_media_type (415), body_too_large (413) or bad_request
// (400).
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
