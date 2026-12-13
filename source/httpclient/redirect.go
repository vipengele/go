package httpclient

import (
	"fmt"
	"net/http"
	"strings"
)

// defaultMaxRedirects is the number of redirects a RedirectPolicy follows when its MaxRedirects is
// not positive. It is the limit net/http's Client applies when it has no CheckRedirect.
const defaultMaxRedirects = 10

// A RedirectPolicy decides which redirects an Engine follows. Its zero value follows up to 10
// redirects to the host of the original request and refuses a redirect to any other host.
//
// A host is the hostname of the request's URL, compared without regard to case; the scheme and the
// port are not compared, so a redirect from http://example.com to https://example.com:8443 stays
// on the same host. Each redirect is compared with the original request, not with the previous
// hop.
//
// NewEngine applies a RedirectPolicy itself. For a caller's own *http.Client, set the client's
// CheckRedirect to the policy's CheckRedirect method before passing it to NewClientEngine.
type RedirectPolicy struct {
	// AllowOtherHosts lets a redirect reach a host other than that of the original request.
	// net/http's Client drops the Authorization, Www-Authenticate and Cookie headers it was given
	// when it follows such a redirect.
	AllowOtherHosts bool

	// MaxRedirects is the number of redirects followed for one request before the request fails.
	// Zero or less means 10.
	MaxRedirects int
}

// CheckRedirect reports whether req, the redirect about to be followed, is allowed after the
// requests in via, oldest first. Its signature is that of http.Client's CheckRedirect field.
//
// It returns a *RedirectHostError for a redirect to another host the policy does not allow, and an
// error naming the limit when via already holds MaxRedirects requests.
func (p RedirectPolicy) CheckRedirect(req *http.Request, via []*http.Request) error {
	limit := p.MaxRedirects
	if limit <= 0 {
		limit = defaultMaxRedirects
	}

	if len(via) >= limit {
		return fmt.Errorf("httpclient: stopped after %d redirects", limit)
	}

	if p.AllowOtherHosts || len(via) == 0 {
		return nil
	}

	from := via[0].URL.Hostname()
	to := req.URL.Hostname()

	if !strings.EqualFold(from, to) {
		return &RedirectHostError{From: from, To: to, Location: req.URL.String()}
	}

	return nil
}

// A RedirectHostError is the refusal of a redirect to a host other than that of the original
// request, by a RedirectPolicy that does not allow other hosts. An Engine returns it wrapped, so a
// caller matches it with errors.As.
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
