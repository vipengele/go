package httpserver

import (
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"net/http"
	"net/url"
	"path"
	"strings"
)

// Authenticator decides whether a request carries valid credentials. Authenticate returns nil for
// an authenticated request and an error otherwise; the error never contains a credential.
// Challenge is the value of the WWW-Authenticate header sent with a rejection, or empty for a
// scheme that has none, which sends no such header.
//
// A rejected request is a 401 CodeUnauthenticated Rejection, answered by the error handler chain:
// a handler may answer it in another form, a redirect say. Whatever the handler does, a 401 or any
// other non-3xx status carries the challenge.
// Authenticate runs before the body limit applies, so an authenticator that reads the body must
// bound the read itself, for example with http.MaxBytesReader.
type Authenticator interface {
	Authenticate(r *http.Request) error
	Challenge() string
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
// matched case-insensitively (RFC 7235), against the token the func returns. The func is called
// on every request, so a rotated token takes effect at once. The comparison is of SHA-256 digests
// in constant time, which reveals the content of neither token. Hashing each token takes time that
// follows its length, so the comparison does not hide the length of either: the length of the
// expected token is configuration, not a secret. An empty expected token, or a nil func, rejects
// every request.
func BearerToken(token func() string) Authenticator {
	return bearerToken{token: token}
}

type bearerToken struct {
	token func() string
}

func (b bearerToken) Challenge() string { return "Bearer" }

func (b bearerToken) Authenticate(r *http.Request) error {
	if b.token == nil {
		return errors.New("no token is configured")
	}
	expected := b.token()
	if expected == "" {
		return errors.New("no token is configured")
	}

	header := r.Header.Get("Authorization")
	if header == "" {
		return errors.New("missing Authorization header")
	}
	scheme, presented, ok := strings.Cut(header, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return errors.New("authorization scheme is not Bearer")
	}
	presented = strings.TrimLeft(presented, " ")
	if presented == "" {
		return errors.New("missing bearer token")
	}

	want := sha256.Sum256([]byte(expected))
	got := sha256.Sum256([]byte(presented))
	if subtle.ConstantTimeCompare(want[:], got[:]) != 1 {
		return errors.New("invalid bearer token")
	}
	return nil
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
func RequireAuth(a Authenticator, unauthenticatedPaths ...string) func(http.Handler) http.Handler {
	open := append([]string(nil), unauthenticatedPaths...)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if canonical(r.URL) && matchesAny(r.URL.Path, open) {
				next.ServeHTTP(w, r)
				return
			}
			if err := a.Authenticate(r); err != nil {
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
			next.ServeHTTP(w, r)
		})
	}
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
