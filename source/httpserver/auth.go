package httpserver

import (
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"

	"go.vipengele.org/commons/logging"
	"go.vipengele.org/commons/securityctx"
)

// Authenticator decides whether a request carries valid credentials and whom they authenticate.
// Authenticate returns the Principal an authenticated request runs as and a nil error, and an error
// otherwise, its Principal ignored; the error never contains a credential. RequireAuth establishes
// the returned Principal as the request's security context, and a nil Principal or one
// securityctx.Validate refuses is answered as a server error, never as a pass.
// Challenge is the value of the WWW-Authenticate header sent with a rejection, or empty for a
// scheme that has none, which sends no such header.
//
// A rejected request is a 401 CodeUnauthenticated Rejection, answered by the error handler chain:
// a handler may answer it in another form, a redirect say. Whatever the handler does, a 401 or any
// other non-3xx status carries the challenge. The exception is an authenticator that implements
// UnauthenticatedResponder and whose RespondUnauthenticated returns true: its own response is the
// answer, no Rejection is raised and no WWW-Authenticate header is sent unless it sets one. A
// responder that writes a 401 sets the challenge itself (RFC 7235).
// Authenticate runs before the body limit applies, so an authenticator that reads the body must
// bound the read itself, for example with http.MaxBytesReader.
type Authenticator interface {
	Authenticate(r *http.Request) (securityctx.Principal, error)
	Challenge() string
}

// UnauthenticatedResponder is implemented by an Authenticator that answers a request it rejects
// itself, instead of through a 401 Rejection. RequireAuth calls RespondUnauthenticated with the
// error Authenticate returned, "Cache-Control: no-store" set and no WWW-Authenticate header.
//
// It returns true when it has written the response, which is then the answer: no Rejection is
// raised and the error handler chain does not run. It returns false when it has written nothing and
// set no header, and the request is then rejected with the 401 as if the method did not exist. A
// header set before a false is removed, so it never reaches the 401. A false after any of the
// response was sent, its status, a byte of its body, a flush or a hijack, is logged at Error level,
// and the response is left as written with no Rejection raised. A panic reaches Recover, which
// answers it as it answers any other.
//
// RequireAuth looks for the method once, when it is built, by a type assertion on the
// Authenticator, so a wrapper that embeds the Authenticator interface hides it and the request is
// answered by the 401; such a wrapper must forward the method itself.
//
// RespondUnauthenticated runs before the body limit applies, so a responder that reads the body
// must bound the read itself, for example with http.MaxBytesReader.
type UnauthenticatedResponder interface {
	RespondUnauthenticated(w http.ResponseWriter, r *http.Request, err error) bool
}

// ErrNilAuthenticator is what Build returns when the authenticator factory is nil or returns a
// nil Authenticator. A nil pointer, map, slice, func or chan stored in the returned Authenticator
// interface counts as nil too.
var ErrNilAuthenticator = errors.New("httpserver: nil authenticator")

// Static returns the authenticator factory, for Builder.Authenticator, of an authenticator that
// needs nothing from the server: it returns a whatever Binding it is given. Static(nil) returns
// nil, which Build reports as ErrNilAuthenticator, as it does a nil pointer, map, slice, func or
// chan stored in a.
func Static(a Authenticator) func(*Binding) Authenticator {
	return func(*Binding) Authenticator { return a }
}

// BearerToken authenticates a request whose Authorization header is "Bearer <token>", the scheme
// matched case-insensitively (RFC 7235), against the token the func returns, as principal. The
// func is called on every request, so a rotated token takes effect at once. The comparison is of
// SHA-256 digests in constant time, which reveals the content of neither token. Hashing each token
// takes time that follows its length, so the comparison does not hide the length of either: the
// length of the expected token is configuration, not a secret. An empty expected token, a nil
// func, or a principal securityctx.Validate refuses, a nil one included, rejects every request.
func BearerToken(token func() string, principal securityctx.Principal) Authenticator {
	return bearerToken{token: token, principal: principal}
}

type bearerToken struct {
	token     func() string
	principal securityctx.Principal
}

func (b bearerToken) Challenge() string { return "Bearer" }

func (b bearerToken) Authenticate(r *http.Request) (securityctx.Principal, error) {
	if securityctx.Validate(b.principal) != nil {
		return nil, errors.New("no valid principal is configured")
	}
	if b.token == nil {
		return nil, errors.New("no token is configured")
	}
	expected := b.token()
	if expected == "" {
		return nil, errors.New("no token is configured")
	}

	header := r.Header.Get("Authorization")
	if header == "" {
		return nil, errors.New("missing Authorization header")
	}
	scheme, presented, ok := strings.Cut(header, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return nil, errors.New("authorization scheme is not Bearer")
	}
	presented = strings.TrimLeft(presented, " ")
	if presented == "" {
		return nil, errors.New("missing bearer token")
	}

	want := sha256.Sum256([]byte(expected))
	got := sha256.Sum256([]byte(presented))
	if subtle.ConstantTimeCompare(want[:], got[:]) != 1 {
		return nil, errors.New("invalid bearer token")
	}
	return b.principal, nil
}

// RequireAuth returns middleware that rejects every request a rejects with a 401
// CodeUnauthenticated Rejection, answered by Reject, whose Err is a's error and whose Header holds
// "WWW-Authenticate: <a.Challenge()>" when the challenge is not empty. A request skips authentication
// only when its path is canonical and matches one of unauthenticatedPaths. A path is canonical
// when r.URL.RawPath is empty, so no escape such as "%2F" makes the raw path differ from the
// decoded one, and the decoded path is already rooted and cleaned by path.Clean, a trailing slash
// kept. Matching then follows http.ServeMux: an entry without a trailing slash ("/livez") matches
// that path exactly, and an entry with one ("/probe/") matches itself and every path below it but
// not "/probe". Every other request is authenticated, so "/x/../livez", "//livez" and
// "/x%2F..%2Flivez" need credentials: a handler that routes on the raw path, or without cleaning
// it, would otherwise serve a protected route to a request matched as an open one. The check
// runs before next, so an http.ServeMux behind it never gets to redirect a non-canonical path:
// a client that sends no credentials has to request the canonical path itself.
//
// A request a authenticates reaches next with its context holding a security context, established
// by securityctx.Establish, running as the Principal a returned; an open path reaches next with the
// request unchanged, and a rejected one never reaches it. When Establish fails, because the
// request's context holds no execution context (a handler chain without the request-ID middleware
// of a server built by the Builder) or securityctx.Validate refuses the Principal, the failure is logged at Error
// level and the request is answered with a 500 CodeInternal Rejection, whose Err is Establish's
// error, through Reject; next is not called. A chain assembled by hand therefore starts a unit of work
// for each request before RequireAuth, with execctx.NewUnitOfWork or execctx.ContinueFrom, and closes it
// when the request ends.
//
// When a implements UnauthenticatedResponder, a rejected request is first offered to its
// RespondUnauthenticated, and the 401 is raised only when it returns false. Whichever answers, the
// error of a is logged at Debug level, with the method and the cleaned path, to the logger of the
// server the request came through. The record carries the request's ID only as the request_id
// execution-context property, which a server built by the Builder sets and a handler chain
// without its request-ID middleware lacks.
func RequireAuth(a Authenticator, unauthenticatedPaths ...string) func(http.Handler) http.Handler {
	return requireAuth(a, openPaths(unauthenticatedPaths))
}

// openPaths returns the decision that opens a request whose path is canonical and matches one of
// paths, as RequireAuth describes.
func openPaths(paths []string) func(*http.Request) bool {
	paths = slices.Clone(paths)
	return func(r *http.Request) bool {
		return canonical(r.URL) && matchesAny(r.URL.Path, paths)
	}
}

// requireAuth is RequireAuth with open deciding which requests skip authentication.
func requireAuth(a Authenticator, open func(*http.Request) bool) func(http.Handler) http.Handler {
	responder, _ := a.(UnauthenticatedResponder)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if open(r) {
				next.ServeHTTP(w, r)
				return
			}
			principal, err := a.Authenticate(r)
			if err != nil {
				logger := errorChainFrom(r.Context()).logger
				logger.DebugContext(r.Context(), "http request unauthenticated",
					slog.String("method", r.Method),
					slog.String("path", cleanPath(r.URL.Path)),
					slog.String("error", err.Error()),
				)
				if responder != nil && respond(responder, w, r, err, logger) {
					return
				}
				rej := &Rejection{
					Status:  http.StatusUnauthorized,
					Code:    CodeUnauthenticated,
					Message: "missing or invalid credentials",
					Err:     err,
				}
				if challenge := a.Challenge(); challenge != "" {
					rej.Header = http.Header{"Www-Authenticate": {challenge}}
				}
				Reject(w, r, rej)
				return
			}
			ctx, err := securityctx.Establish(r.Context(), principal)
			if err != nil {
				errorChainFrom(r.Context()).logger.ErrorContext(r.Context(), "http request security context not established",
					slog.String("method", r.Method),
					slog.String("path", cleanPath(r.URL.Path)),
					slog.String("error", err.Error()),
				)
				Reject(w, r, &Rejection{
					Status:  http.StatusInternalServerError,
					Code:    CodeInternal,
					Message: "internal server error",
					Err:     err,
				})
				return
			}
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// respond offers the rejected request to rr and reports whether the response is answered: true when
// rr wrote it, and when rr returned false after sending part of it, which is logged. A false
// otherwise restores the headers w carried before the call.
func respond(rr UnauthenticatedResponder, w http.ResponseWriter, r *http.Request, err error, logger *logging.Logger) bool {
	before := w.Header().Clone()
	w.Header().Set("Cache-Control", "no-store")
	rw := &recoverWriter{ResponseWriter: w}
	if rr.RespondUnauthenticated(rw, r, err) {
		return true
	}
	if rw.written {
		logger.ErrorContext(r.Context(), "http unauthenticated responder returned false after the response began",
			slog.String("method", r.Method),
			slog.String("path", cleanPath(r.URL.Path)),
		)
		return true
	}
	clear(w.Header())
	maps.Copy(w.Header(), before)
	return false
}

// canonical reports whether u's path is one every handler sees alike: no escaping that differs
// from the default, and a decoded path that cleanPath leaves unchanged.
func canonical(u *url.URL) bool {
	return u.RawPath == "" && cleanPath(u.Path) == u.Path
}

// cleanPath returns p rooted and cleaned by path.Clean, keeping a trailing slash, as http.ServeMux
// cleans a request path before matching it.
func cleanPath(p string) string {
	if p == "" {
		return "/"
	}
	if p[0] != '/' {
		p = "/" + p
	}
	cleaned := path.Clean(p)
	if strings.HasSuffix(p, "/") && cleaned != "/" {
		cleaned += "/"
	}
	return cleaned
}

func matchesAny(p string, patterns []string) bool {
	for _, pattern := range patterns {
		if strings.HasSuffix(pattern, "/") {
			if strings.HasPrefix(p, pattern) {
				return true
			}
		} else if p == pattern {
			return true
		}
	}
	return false
}
