package httpclient

import (
	"net"
	"net/http"
	"time"
)

// An Engine is the innermost Transport: it owns the connections and speaks the wire protocol. It
// sends each request through an *http.Client, so the client's redirect policy, cookie jar and
// Timeout apply beneath every Filter.
//
// An Engine meets the Transport obligations: it sends a clone of the request, because
// http.Client.Do adds the cookie jar's cookies to the request it is given. On error, RoundTrip
// returns a nil response.
//
// An Engine is safe for concurrent use.
type Engine struct {
	client *http.Client
}

// NewEngine returns the default Engine: net/http's Transport, with the settings of
// http.DefaultTransport, negotiating HTTP/2 over TLS through ALPN and speaking HTTP/1.1 otherwise.
// It follows redirects as policy decides, keeps no cookies and sets no timeout of its own; the
// request's context bounds each request.
//
// Each call returns an Engine with a connection pool of its own, independent of
// http.DefaultTransport.
func NewEngine(policy RedirectPolicy) *Engine {
	return newEngine(defaultTransport(), policy)
}

// NewClientEngine returns an Engine that sends each request through client.Do. The behaviour is
// that of the client's Transport, and the client's CheckRedirect, Jar and Timeout apply to every
// request. A RedirectPolicy applies to it as the client's CheckRedirect.
//
// NewClientEngine panics when client is nil: an Engine over no client cannot send a request, and
// http.DefaultClient is a value any package can change.
func NewClientEngine(client *http.Client) *Engine {
	if client == nil {
		panic("httpclient: NewClientEngine called with a nil *http.Client")
	}

	return &Engine{client: client}
}

// RoundTrip sends req and returns its response, after any redirects the Engine follows.
func (e *Engine) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := e.client.Do(req.Clone(req.Context()))
	if err != nil {
		// http.Client.Do returns the last response, its body already closed, when CheckRedirect
		// refuses a redirect. A Transport returns no response with an error.
		return nil, err
	}

	return resp, nil
}

// newEngine returns an Engine over transport that follows redirects as policy decides.
func newEngine(transport *http.Transport, policy RedirectPolicy) *Engine {
	return &Engine{client: &http.Client{
		Transport:     transport,
		CheckRedirect: policy.CheckRedirect,
	}}
}

// defaultTransport returns a net/http Transport with the settings of http.DefaultTransport. It is
// built here rather than cloned from http.DefaultTransport, which any package can replace with a
// RoundTripper of another type or settings.
func defaultTransport() *http.Transport {
	dialer := &net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
	}

	return &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
}
