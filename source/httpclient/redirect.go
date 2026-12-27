package httpclient

import (
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"
)

// defaultMaxRedirects is the number of redirects a RedirectPolicy follows when its MaxRedirects is
// not positive. It is the limit net/http's Client applies when it has no CheckRedirect.
const defaultMaxRedirects = 10

// A RedirectPolicy decides which redirects an Engine follows. Its zero value follows up to 10
// redirects to the host of the original request, refuses a redirect to any other host, refuses a
// redirect from an https hop to a URL that is not https, refuses a redirect that replays the
// request body to another authority, and refuses a redirect that replays a body declared with
// trailers.
//
// A host is the hostname of the request's URL; the scheme and the port are not part of it, so a
// redirect from http://example.com to https://example.com:8443 stays on the same host. Two
// hostnames that are both ASCII are compared without regard to case. A hostname holding any
// non-ASCII byte matches only an identical one, so two Unicode spellings that fold to the same
// letters, such as σ and ς, are different hosts. The zone of an IPv6 address, after its '%', is
// compared exactly: fe80::1%eth0 and fe80::1%ETH0 are different hosts. The host of each redirect
// is compared with the original request, not with the previous hop.
//
// A redirect from an https hop to a URL that is not https is refused: what the request carries,
// headers and a replayed body included, would go out in cleartext. The scheme of each redirect is
// compared with the hop it comes from, so http://a to https://a to http://a is refused at its
// second redirect. An upgrade from http to https is followed. The downgrade check applies whether
// or not AllowOtherHosts is set.
//
// The authority of a request is the scheme of its URL, compared without regard to case, the
// hostname, compared as a host is, and the port as written, an absent port standing for the scheme's default (80 for http, 443 for https):
// https://example.com and https://example.com:443 are one authority, and https://example.com:0443
// is another, since a proxy's NO_PROXY match compares the port as written and can route the two
// differently. The hostname localhost spelled in lowercase is another authority from any other
// spelling of it, such as LOCALHOST, though the two are one host: http.ProxyFromEnvironment
// sends only the lowercase spelling directly, and routes any other through a configured proxy.
// A request whose Host field is set is sent to a second authority, its HTTP authority, which is
// that Host; otherwise its HTTP authority is that of its URL. net/http leaves Host empty on a redirect to an absolute URL, so a
// request sent to a gateway with Host naming a tenant and redirected to the gateway's own URL
// reaches another HTTP authority. A redirect is to another authority when its URL authority or its
// HTTP authority differs from that of the original request.
//
// net/http keeps the Host of the hop a redirect comes from when the Location has no scheme and
// that Host differs textually from the hop's URL host, and an *http.Client's Jar adds the cookies
// of the Host's authority, not of the URL's, after CheckRedirect returns. CheckRedirect empties the
// Host of a followed redirect whose URL authority differs from the original request's, so the
// redirect is addressed, and its jar cookies chosen, by its URL.
//
// A followed redirect to another authority loses the Authorization, Proxy-Authorization,
// Www-Authenticate, Proxy-Authenticate, Cookie, Cookie2, Referer and X-Amz-Security-Token headers,
// under any spelling of their names. Another port on the same hostname, a subdomain, another scheme
// and an upgrade from http://example.com to https://example.com are each another authority; only
// the same scheme and hostname on the same effective port, with the same HTTP authority, keeps those headers, and
// only then is a body replayed without AllowOtherHosts. This applies
// whether or not AllowOtherHosts is set. Every other header, a custom API-key header included, is
// forwarded on every followed redirect. Cookies an *http.Client's Jar adds follow their own scope.
//
// net/http sets the Referer of each redirect to the URL of the hop it comes from, query included,
// so a redirect that leaves the authority of the previous hop also loses its Referer, under any
// spelling of the name, even when it returns to the authority of the original request. A Referer
// that a followed redirect keeps is cut at its first '#', under any spelling of the name, so it
// never carries the fragment of the hop it names.
//
// A redirect that replays the request body, a 307 or 308 of a request with GetBody, to another
// authority is refused with a *RedirectBodyError unless AllowOtherHosts is set. A redirect that
// replays the body of an original request that declares trailers is refused with a
// *RedirectBodyError whatever the authority, and whether or not AllowOtherHosts is set: the
// trailer values live in the caller's Trailer map, which the original hop's body may still be
// writing while the redirect is sent, and they may carry a credential. A redirect that sends no
// body is not affected.
//
// An Engine records whether the original request declares trailers before it sends it, and the
// policy reads that record rather than the Trailer map the first hop's body may be writing. A
// policy set as the CheckRedirect of an *http.Client used without an Engine has no such record:
// it counts an original request whose Trailer field holds a non-nil map, empty or not, as
// declaring trailers, reading the field and never the map the body writes.
//
// net/http calls the request's GetBody to build the replay body of a 307 or 308 before it calls
// CheckRedirect, so on a redirect that replays the body GetBody runs before the policy decides,
// even on a redirect the policy refuses. When GetBody fails, its error is what the request
// returns, wrapped in a *url.Error, and no *RedirectBodyError is returned. GetBody is called
// synchronously and is given no context, so the request's context does not interrupt it: a
// GetBody that can block bounds its own work.
//
// NewEngine applies a RedirectPolicy itself, and NewEngineWithRedirects takes the caller's own rule. For a caller's own *http.Client, set the client's
// CheckRedirect to the policy's CheckRedirect method before passing it to NewClientEngine.
type RedirectPolicy struct {
	// AllowOtherHosts lets a redirect reach a host other than that of the original request, and
	// lets a redirect replay the request body to another authority. Such a redirect is to another
	// authority, so it loses the Authorization, Proxy-Authorization, Www-Authenticate,
	// Proxy-Authenticate, Cookie, Cookie2, Referer and X-Amz-Security-Token headers; every other
	// header the request carries, and the body it replays, is forwarded to the other authority. A
	// redirect that replays a body declared with trailers is refused even so.
	AllowOtherHosts bool

	// AllowInsecureDowngrade lets a redirect take an https hop to a URL that is not https,
	// sending what the request carries in cleartext. A scheme is part of the authority, so such a
	// redirect is to another authority even on the same host and port: it loses the credential
	// headers and the Referer, and replays a body only when AllowOtherHosts is set.
	AllowInsecureDowngrade bool

	// MaxRedirects is the number of redirects followed for one request; the redirect after them
	// fails the request. Zero or less means 10.
	MaxRedirects int
}

// CheckRedirect reports whether req, the redirect about to be followed, is allowed after the
// requests in via, oldest first: via[0] is the original request and each later one a redirect
// already followed. Its signature is that of http.Client's CheckRedirect field.
//
// It returns a *RedirectLimitError when via already holds the original request and
// MaxRedirects redirects, then a *RedirectSchemeError for a downgrade from https the policy does
// not allow, then a *RedirectHostError for a redirect to another host the policy does not allow,
// then a *RedirectBodyError for a body replayed when via[0] declares trailers, or replayed to
// another authority the policy does not allow. When it allows a redirect to another authority
// than via[0]'s, it deletes the credential headers from req.Header, and when it allows a redirect
// to another authority than that of the last request in via, it deletes the Referer; a Referer it
// keeps is cut at its first '#'. When it allows a redirect whose URL authority differs from
// via[0]'s, it empties req.Host.
func (p RedirectPolicy) CheckRedirect(req *http.Request, via []*http.Request) error {
	limit := p.MaxRedirects
	if limit <= 0 {
		limit = defaultMaxRedirects
	}

	if len(via) > limit {
		return &RedirectLimitError{Limit: limit, Location: req.URL.String()}
	}

	if len(via) == 0 {
		return nil
	}

	previous := via[len(via)-1].URL

	if !p.AllowInsecureDowngrade && strings.EqualFold(previous.Scheme, "https") &&
		!strings.EqualFold(req.URL.Scheme, "https") {
		return &RedirectSchemeError{From: previous.Scheme, To: req.URL.Scheme, Location: req.URL.String()}
	}

	original := via[0]

	if !p.AllowOtherHosts {
		from := original.URL.Hostname()
		to := req.URL.Hostname()

		if !sameHost(from, to) {
			return &RedirectHostError{From: from, To: to, Location: req.URL.String()}
		}
	}

	crosses := !sameRequestAuthority(original, req)
	replays := req.Body != nil && req.Body != http.NoBody

	// The trailer values of a replayed body are set on the original request's Trailer map, which
	// net/http may still be writing for the first hop when the redirect is sent.
	if replays && (declaresTrailers(original) || (crosses && !p.AllowOtherHosts)) {
		from, to := differingAuthorities(original, req)

		return &RedirectBodyError{From: from, To: to, Location: req.URL.String()}
	}

	// net/http keeps the previous hop's Host on a redirect to a Location with no scheme when that
	// Host differs textually from the URL's host, and looks up the jar's cookies by Host after
	// CheckRedirect returns: a kept Host would send the original authority's cookies to the URL's.
	if req.Host != "" && !sameAuthority(req.URL, original.URL) {
		req.Host = ""
	}

	if crosses {
		deleteHeaders(req.Header, credentialHeaders())
	}

	if !sameRequestAuthority(via[len(via)-1], req) {
		deleteHeaders(req.Header, []string{"Referer"})
	}

	stripRefererFragments(req.Header)

	return nil
}

// stripRefererFragments cuts every value of every key of h that canonicalises to Referer at its
// first '#'. net/http builds a redirect's Referer from the previous hop's URL, fragment included,
// and a fragment can carry a credential, such as an OAuth implicit-flow token. The cut values go
// into a new slice: net/http copies a header to every redirect under the same slice, so writing
// into it would change the headers of the hops after this one.
func stripRefererFragments(h http.Header) {
	for key, values := range h {
		if http.CanonicalHeaderKey(key) != "Referer" {
			continue
		}

		cut := make([]string, len(values))
		for i, value := range values {
			cut[i], _, _ = strings.Cut(value, "#")
		}

		h[key] = cut
	}
}

// trailersDeclaredKey is the context key under which an Engine records whether the request it
// sends declares trailers. net/http gives every redirect the context of the original request.
type trailersDeclaredKey struct{}

// declaresTrailers reports whether original, the first request of a redirect chain, declares
// trailers: as the Engine that sent it recorded in its context, read before the first hop's body
// could write the Trailer map, and otherwise by its Trailer field holding a non-nil map. The
// field is read and the map is not: the first hop's body may be writing the map.
func declaresTrailers(original *http.Request) bool {
	if declared, ok := original.Context().Value(trailersDeclaredKey{}).(bool); ok {
		return declared
	}

	return original.Trailer != nil
}

// credentialHeaders returns the canonical names of the headers a redirect to another authority
// loses.
func credentialHeaders() []string {
	return []string{
		"Authorization", "Proxy-Authorization", "Www-Authenticate", "Proxy-Authenticate",
		"Cookie", "Cookie2", "Referer", "X-Amz-Security-Token",
	}
}

// deleteHeaders deletes from h every key whose canonical form is one of names. net/http copies the
// original request's headers to a redirect under their stored keys, so a key such as
// "authorization" set directly in the map survives h.Del, which removes only the canonical key.
func deleteHeaders(h http.Header, names []string) {
	for key := range h {
		if slices.Contains(names, http.CanonicalHeaderKey(key)) {
			delete(h, key)
		}
	}
}

// sameHost reports whether the hostnames a and b name one host. The address before any '%'
// compares without regard to case when both are ASCII, and only when identical when either holds
// a non-ASCII byte: Unicode case folding would match distinct hostnames, such as those spelled
// with σ and ς, that resolve apart. The IPv6 zone after the '%' compares exactly, since an
// interface name is case-sensitive.
func sameHost(a, b string) bool {
	addressA, zoneA, zonedA := strings.Cut(a, "%")
	addressB, zoneB, zonedB := strings.Cut(b, "%")

	if zonedA != zonedB || zoneA != zoneB {
		return false
	}

	if isASCII(addressA) && isASCII(addressB) {
		return strings.EqualFold(addressA, addressB)
	}

	return addressA == addressB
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
// effective port, with the lowercase hostname localhost matching only itself.
// http.ProxyFromEnvironment bypasses the proxy for the exact hostname "localhost" and no other
// spelling, so localhost and LOCALHOST can be routed apart.
func sameAuthority(a, b *url.URL) bool {
	hostA, hostB := a.Hostname(), b.Hostname()

	return sameHost(hostA, hostB) && (hostA == "localhost") == (hostB == "localhost") &&
		effectivePort(a) == effectivePort(b)
}

// sameRequestAuthority reports whether a and b have the same URL scheme, compared without regard
// to case, the same URL authority and the same HTTP authority, as hostAuthority gives it.
func sameRequestAuthority(a, b *http.Request) bool {
	return strings.EqualFold(a.URL.Scheme, b.URL.Scheme) && sameAuthority(a.URL, b.URL) && sameAuthority(hostAuthority(a), hostAuthority(b))
}

// hostAuthority returns the authority r is sent to over HTTP, as a URL of r's scheme: its Host
// when set, since Host overrides the Host header the URL would give, and otherwise its URL.
func hostAuthority(r *http.Request) *url.URL {
	if r.Host == "" {
		return r.URL
	}

	return &url.URL{Scheme: r.URL.Scheme, Host: r.Host}
}

// differingAuthorities returns the host:port authorities of from and to that differ: those of
// their URLs when the URLs differ in authority, and their HTTP authorities otherwise. When the
// host:port authorities are equal and the schemes differ, each is prefixed with its lowercased
// scheme so the two are distinguishable.
func differingAuthorities(from, to *http.Request) (string, string) {
	a, b := from.URL, to.URL
	if sameAuthority(a, b) {
		a, b = hostAuthority(from), hostAuthority(to)
	}

	if sameAuthority(a, b) && !strings.EqualFold(a.Scheme, b.Scheme) {
		return strings.ToLower(a.Scheme) + "://" + authority(a), strings.ToLower(b.Scheme) + "://" + authority(b)
	}

	return authority(a), authority(b)
}

// authority returns the hostname of u and its effective port, joined as host:port.
func authority(u *url.URL) string {
	return net.JoinHostPort(u.Hostname(), effectivePort(u))
}

// effectivePort returns the port of u exactly as written, or the default port of its scheme when
// it names none: 80 for http, 443 for https, and empty for any other scheme. A port is not read as
// a number: http.ProxyFromEnvironment matches NO_PROXY against the port as written, so 443 and
// 0443 can be sent through different proxies.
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

	// Location is the URL the redirect names.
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

	// Location is the URL the redirect names.
	Location string
}

// Error describes the refused redirect.
func (e *RedirectSchemeError) Error() string {
	return fmt.Sprintf("httpclient: redirect from scheme %q to scheme %q refused: %s", e.From, e.To, e.Location)
}

// A RedirectBodyError is the refusal of a redirect that replays the request body, a 307 or 308 of
// a request with GetBody: to an authority other than that of the original request, by a
// RedirectPolicy that does not allow other hosts, or, by any RedirectPolicy, of an original
// request that declares trailers, when From and To can name one authority. An Engine returns it
// wrapped in a *url.Error, so a caller matches it with errors.As.
//
// net/http calls the request's GetBody before the policy decides, so when GetBody fails on such a
// redirect the request returns that error, wrapped in a *url.Error, and no *RedirectBodyError.
type RedirectBodyError struct {
	// From is the host:port authority of the original request: that of its URL when the URLs
	// differ in authority, and its HTTP authority, its Host when set, otherwise. When that
	// host:port is the one To names and only the scheme differs, From is prefixed with the
	// original request's scheme in lowercase, as in https://example.com:8443.
	From string

	// To is the host:port authority the redirect names, taken as From is, and prefixed with the
	// redirect's scheme in lowercase when From is.
	To string

	// Location is the URL the redirect names.
	Location string
}

// Error describes the refused redirect.
func (e *RedirectBodyError) Error() string {
	return fmt.Sprintf("httpclient: redirect replaying the request body from %q to %q refused: %s", e.From, e.To, e.Location)
}

// A RedirectLimitError is the refusal of the redirect that follows the MaxRedirects redirects of a
// RedirectPolicy. An Engine returns it wrapped in a *url.Error, so a caller matches it with
// errors.As.
type RedirectLimitError struct {
	// Limit is the number of redirects the policy follows for one request.
	Limit int

	// Location is the URL the refused redirect names.
	Location string
}

// Error describes the refused redirect.
func (e *RedirectLimitError) Error() string {
	return fmt.Sprintf("httpclient: stopped after %d redirects", e.Limit)
}
