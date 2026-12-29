package rest

import (
	"errors"
	"net/http"
	"net/url"
	"strings"

	"go.vipengele.org/httpclient"
)

// newEngine returns the Transport that sends the requests, through a copy of client when it is not
// nil, and follows redirects as checkRedirect decides.
func newEngine(client *http.Client) httpclient.Transport {
	var engine *httpclient.Engine

	if client == nil {
		engine = httpclient.NewEngineWithRedirects(checkRedirect(nil))
	} else {
		own := *client
		own.CheckRedirect = checkRedirect(client.CheckRedirect)
		engine = httpclient.NewClientEngine(&own)
	}

	return httpclient.TransportFunc(func(req *http.Request) (*http.Response, error) {
		resp, err := engine.RoundTrip(req)

		// net/http wraps the refusal in an error quoting the Location whole, and the query of a
		// download's Location holds a token.
		var host *httpclient.RedirectHostError
		if errors.As(err, &host) {
			return nil, host
		}

		return resp, err
	})
}

// checkRedirect returns the CheckRedirect of the client. A redirect off the origin of the request,
// its scheme, host and port, is refused, and the rest is left to httpclient's RedirectPolicy and then
// to next, a caller's own rule, when it is not nil.
//
// A redirect that changes the method is not followed, so its 3xx is the answer. net/http sends a POST
// on as a GET without its body: the answer to that GET says nothing about the write, and a rate limit
// among such answers would have a write that was done sent again.
func checkRedirect(next func(*http.Request, []*http.Request) error) func(*http.Request, []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		from, to := via[0].URL, req.URL
		if !sameOrigin(from, to) {
			location := url.URL{Scheme: to.Scheme, Host: to.Host, Path: to.Path, RawPath: to.RawPath}

			return &httpclient.RedirectHostError{From: from.Hostname(), To: to.Hostname(), Location: location.String()}
		}

		if req.Method != via[0].Method {
			return http.ErrUseLastResponse
		}

		if err := (httpclient.RedirectPolicy{}).CheckRedirect(req, via); err != nil {
			return err
		}

		return askCaller(next, req, via)
	}
}

// askCaller returns what next, a caller's own CheckRedirect or nil for none, decides on a redirect.
func askCaller(next func(*http.Request, []*http.Request) error, req *http.Request, via []*http.Request) error {
	if next == nil {
		return nil
	}

	err := next(req, via)
	if err == nil || errors.Is(err, http.ErrUseLastResponse) {
		return err
	}

	return &redirectRefusedError{err: err}
}

// A redirectRefusedError is a refusal by the caller's own CheckRedirect. It tells the classifier a
// decision, which holds for every attempt, from a lost connection.
type redirectRefusedError struct {
	err error
}

func (e *redirectRefusedError) Error() string { return e.err.Error() }

func (e *redirectRefusedError) Unwrap() error { return e.err }

// sameOrigin reports whether a and b have the same scheme, host and effective port.
func sameOrigin(a, b *url.URL) bool {
	return strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Hostname(), b.Hostname()) &&
		effectivePort(a) == effectivePort(b)
}

// effectivePort returns the port of u, or the default port of its scheme when it names none.
func effectivePort(u *url.URL) string {
	switch {
	case u.Port() != "":
		return u.Port()
	case strings.EqualFold(u.Scheme, "https"):
		return "443"
	default:
		return "80"
	}
}
