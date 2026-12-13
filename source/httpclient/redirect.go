package httpclient

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"
)

// defaultMaxRedirects is the number of redirects a RedirectPolicy follows when its MaxRedirects is
// not positive. It is the limit net/http's Client applies when it has no CheckRedirect.
const defaultMaxRedirects = 10

// A RedirectPolicy decides which redirects an Engine follows. Its zero value follows up to 10
// redirects to the host of the original request, refuses a redirect to any other host, and
// refuses a redirect from an https hop to a URL that is not https.
//
// A host is the hostname of the request's URL; the scheme and the port are not part of it, so a
// redirect from http://example.com to https://example.com:8443 stays on the same host. Two
// hostnames that are both ASCII are compared without regard to case. A hostname holding any
// non-ASCII byte matches only an identical one, so two Unicode spellings that fold to the same
// letters, such as σ and ς, are different hosts. The host of each redirect is compared with the
// original request, not with the previous hop.
//
// A redirect from an https hop to a URL that is not https is refused: what the request carries,
// headers and a replayed body included, would go out in cleartext. The scheme of each redirect is
// compared with the hop it comes from, so http://a to https://a to http://a is refused at its
// second redirect. An upgrade from http to https is followed. The downgrade check applies whether
// or not AllowOtherHosts is set.
//
// A followed redirect whose authority differs from that of the original request loses the
// Authorization, Www-Authenticate, Cookie, Cookie2 and Referer headers. The authority is the
// hostname, compared as a host is, and the port, an absent port standing for the scheme's
// default (80 for http, 443 for https). Another port on the same hostname, a subdomain, and an
// upgrade from http://example.com to https://example.com are each another authority; only the
// same hostname on the same effective port keeps those headers. This applies whether or not
// AllowOtherHosts is set. Every other header, a custom API-key header included, is forwarded on
// every followed redirect. Cookies an *http.Client's Jar adds follow their own scope.
//
// NewEngine applies a RedirectPolicy itself. For a caller's own *http.Client, set the client's
// CheckRedirect to the policy's CheckRedirect method before passing it to NewClientEngine.
type RedirectPolicy struct {
	// AllowOtherHosts lets a redirect reach a host other than that of the original request. Such a
	// redirect is to another authority, so it loses the Authorization, Www-Authenticate, Cookie,
	// Cookie2 and Referer headers; every other header the request carries is forwarded to the
	// other host.
	AllowOtherHosts bool

	// AllowInsecureDowngrade lets a redirect take an https hop to a URL that is not https,
	// sending what the request carries in cleartext.
	AllowInsecureDowngrade bool

	// MaxRedirects is the number of redirects followed for one request; the redirect after them
	// fails the request. Zero or less means 10.
	MaxRedirects int
}

// CheckRedirect reports whether req, the redirect about to be followed, is allowed after the
// requests in via, oldest first: via[0] is the original request and each later one a redirect
// already followed. Its signature is that of http.Client's CheckRedirect field.
//
// It returns an error naming the limit when via already holds the original request and
// MaxRedirects redirects, then a *RedirectSchemeError for a downgrade from https the policy does
// not allow, then a *RedirectHostError for a redirect to another host the policy does not allow.
// When it allows a redirect to another authority than via[0]'s, it deletes the credential headers
// from req.Header.
func (p RedirectPolicy) CheckRedirect(req *http.Request, via []*http.Request) error {
	limit := p.MaxRedirects
	if limit <= 0 {
		limit = defaultMaxRedirects
	}

	if len(via) > limit {
		return fmt.Errorf("httpclient: stopped after %d redirects", limit)
	}

	if len(via) == 0 {
		return nil
	}

	previous := via[len(via)-1].URL

	if !p.AllowInsecureDowngrade && strings.EqualFold(previous.Scheme, "https") &&
		!strings.EqualFold(req.URL.Scheme, "https") {
		return &RedirectSchemeError{From: previous.Scheme, To: req.URL.Scheme, Location: req.URL.Redacted()}
	}

	original := via[0].URL

	if !p.AllowOtherHosts {
		from := original.Hostname()
		to := req.URL.Hostname()

		if !sameHost(from, to) {
			return &RedirectHostError{From: from, To: to, Location: req.URL.Redacted()}
		}
	}

	if !sameAuthority(original, req.URL) {
		for _, name := range credentialHeaders() {
			req.Header.Del(name)
		}
	}

	return nil
}

// credentialHeaders returns the headers a redirect to another authority loses.
func credentialHeaders() []string {
	return []string{"Authorization", "Www-Authenticate", "Cookie", "Cookie2", "Referer"}
}

// sameHost reports whether the hostnames a and b name one host: without regard to case when both
// are ASCII, and only when identical when either holds a non-ASCII byte. Unicode case folding
// would match distinct hostnames, such as those spelled with σ and ς, that resolve apart.
func sameHost(a, b string) bool {
	if isASCII(a) && isASCII(b) {
		return strings.EqualFold(a, b)
	}

	return a == b
}

// isASCII reports whether s holds only bytes below 0x80.
func isASCII(s string) bool {
	for i := range len(s) {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}

	return true
}

// sameAuthority reports whether a and b name the same hostname, compared by sameHost, on the same
// effective port.
func sameAuthority(a, b *url.URL) bool {
	return sameHost(a.Hostname(), b.Hostname()) && effectivePort(a) == effectivePort(b)
}

// effectivePort returns the port of u, or the default port of its scheme when it names none: 80
// for http, 443 for https, and empty for any other scheme.
func effectivePort(u *url.URL) string {
	if port := u.Port(); port != "" {
		return port
	}

	switch strings.ToLower(u.Scheme) {
	case "http":
		return "80"
	case "https":
		return "443"
	default:
		return ""
	}
}

// A RedirectHostError is the refusal of a redirect to a host other than that of the original
// request, by a RedirectPolicy that does not allow other hosts. An Engine returns it wrapped in a
// *url.Error, so a caller matches it with errors.As.
type RedirectHostError struct {
	// From is the hostname of the original request.
	From string

	// To is the hostname the redirect names.
	To string

	// Location is the URL the redirect names, with the password of its userinfo redacted.
	Location string
}

// Error describes the refused redirect.
func (e *RedirectHostError) Error() string {
	return fmt.Sprintf("httpclient: redirect from host %q to host %q refused: %s", e.From, e.To, e.Location)
}

// A RedirectSchemeError is the refusal of a redirect that takes an https hop to a URL that is not
// https, by a RedirectPolicy that does not allow an insecure downgrade. An Engine returns it
// wrapped in a *url.Error, so a caller matches it with errors.As.
type RedirectSchemeError struct {
	// From is the scheme of the hop the redirect comes from.
	From string

	// To is the scheme the redirect names.
	To string

	// Location is the URL the redirect names, with the password of its userinfo redacted.
	Location string
}

// Error describes the refused redirect.
func (e *RedirectSchemeError) Error() string {
	return fmt.Sprintf("httpclient: redirect from scheme %q to scheme %q refused: %s", e.From, e.To, e.Location)
}
