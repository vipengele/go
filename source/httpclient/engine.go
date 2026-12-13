package httpclient

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// An Engine is the innermost Transport: it owns the connections and speaks the wire protocol. It
// sends each request through an *http.Client, so the client's redirect policy, cookie jar and
// Timeout apply beneath every Filter.
//
// An Engine is a whole client exchange, not a single hop. Installed as the Transport of another
// http.Client, it follows redirects under its own policy, and the outer client's CheckRedirect
// never sees them. A caller who wants the outer client to decide uses NewClientEngine with a client
// whose CheckRedirect returns http.ErrUseLastResponse: the Engine then returns the 3xx response
// itself, and the outer client follows it under its own CheckRedirect. That CheckRedirect closes
// the request body, because net/http builds the replay body of a 307 or 308 before it calls
// CheckRedirect and returns the last response without closing that body:
//
//	func(req *http.Request, _ []*http.Request) error {
//		if req.Body != nil {
//			_ = req.Body.Close()
//		}
//
//		return http.ErrUseLastResponse
//	}
//
// An Engine refuses a request whose Host names another authority than its URL, since a forward
// proxy addresses a plain HTTP request by Host, and a request whose URL is opaque, whose request
// target net/http writes from the opaque text rather than the URL's authority; see RoundTrip.
//
// An Engine meets the Transport obligations: it sends a clone of the request, because
// http.Client.Do adds the cookie jar's cookies to the request it is given. On error, RoundTrip
// returns a nil response, and the URL of a returned *url.Error carries no username, password, query or fragment.
//
// The redaction covers the error RoundTrip returns and nothing beyond it. An outer http.Client
// with the Engine as its Transport wraps that error in a *url.Error of its own, which names the
// URL the outer client was given, query included. An error a read of the response Body returns,
// such as net/http's error for a malformed trailer or for an HTTP/2 GOAWAY, can quote what the
// server sent; the owning terminals of Request redact it, and a caller reading the Body itself
// redacts it. A caller who
// logs the *url.Error of an outer client redacts that itself.
//
// An Engine is safe for concurrent use.
type Engine struct {
	client *http.Client
}

// NewEngine returns the default Engine: net/http's Transport, with the settings of
// http.DefaultTransport, negotiating HTTP/2 over TLS through ALPN and speaking HTTP/1.1 otherwise.
// It follows redirects as policy decides, keeps no cookies and sets no timeout of its own; the
// request's context bounds each request. It refuses a request whose Host differs from its URL's
// authority and a request whose URL is opaque, as RoundTrip describes.
//
// A forward proxy that answers CONNECT with a status other than 200 fails the request with an error
// naming that status and nothing else: net/http reports the proxy's reason phrase as the error's
// text, which is whatever text the proxy sent.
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
// A client with a nonzero Timeout is unfit for an upgrade. net/http wraps every response body, a
// 101's included, in a timer body that exposes only Read and Close, so the upgraded connection's
// Write and CloseWrite are hidden, and once the transport hands the connection over the Timeout no
// longer bounds its reads. A caller who upgrades uses a client without Timeout and bounds the
// exchange with the context passed to Response.
//
// A forward proxy that refuses CONNECT through the client's Transport fails the request as net/http
// reports it, with the proxy's reason phrase as the error's text, which is whatever text the proxy
// sent, unless the Transport's OnProxyConnectResponse fails it first. A caller who logs such errors
// installs an OnProxyConnectResponse that names only the status.
//
// NewClientEngine panics when client is nil: an Engine over no client cannot send a request, and
// http.DefaultClient is a value any package can change.
func NewClientEngine(client *http.Client) *Engine {
	if client == nil {
		panic("httpclient: NewClientEngine called with a nil *http.Client")
	}

	return &Engine{client: client}
}

// RoundTrip sends req and returns its response, after any redirects the Engine follows under its
// own client's CheckRedirect. The response is the end of the whole exchange: an outer
// http.Client's CheckRedirect sees only a 3xx response the Engine returns unfollowed.
//
// A request whose Host is set and names another authority than its URL, by hostname and effective
// port as a RedirectPolicy compares them, is refused with a *ConfigError for "Host" before
// anything is sent. http.ProxyFromEnvironment addresses a plain HTTP request to its forward proxy
// by Host, so such a Host could carry the request and its credentials to another origin. A Host
// equal to the URL's authority, or empty, is accepted, and the Engine sends it as the URL gives it:
// the clone it sends has an empty Host, so the Host header is the URL's authority. net/http keeps a
// Host that differs textually from the URL's host across a redirect to a Location without a scheme,
// and looks up the cookie jar's cookies by Host, so a kept Host would address a redirect to another
// authority by the original one and send it the original authority's cookies.
//
// A request whose URL is opaque (URL.Opaque set) is refused with a *ConfigError for "URL" before
// anything is sent. net/http writes the request target from the opaque text, as scheme:Opaque when
// it starts with "//", and leaves it as written when the request goes to a forward proxy, so the
// target can name another authority than the URL's Host, which the Host check compares.
//
// RoundTrip closes the request body on every refusal, as on every other return.
func (e *Engine) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL != nil && req.URL.Opaque != "" {
		closeRequestBody(req)

		return nil, &ConfigError{Field: "URL", Reason: "is opaque"}
	}

	if req.URL != nil && !sameAuthority(req.URL, hostAuthority(req)) {
		closeRequestBody(req)

		return nil, &ConfigError{Field: "Host", Reason: "differs from the URL's authority"}
	}

	// A RedirectPolicy reads whether the request declares trailers from the context every hop
	// shares, recorded here before the body is sent: the first hop's body may write req.Trailer
	// while a redirect is decided.
	ctx := context.WithValue(req.Context(), trailersDeclaredKey{}, len(req.Trailer) > 0)

	clone := req.Clone(ctx)
	// A chunked body declares its trailers in advance, and its reader sets their values on
	// req.Trailer as it reaches EOF, after the request is sent. Clone gives the clone a copy of
	// the map, which never sees those values, so the clone shares the caller's map instead. Only
	// the first hop shares it: a RedirectPolicy refuses a redirect that replays a body declared
	// with trailers, since net/http may still be writing the first hop from that map.
	clone.Trailer = req.Trailer
	// The Host check accepted req.Host only as the URL's own authority, so the URL gives an
	// equivalent Host header, and net/http carries no Host of the caller's into a redirect.
	clone.Host = ""

	resp, err := e.client.Do(clone) // #nosec G704 -- sending the caller's request to the URL it names is the purpose of an Engine, the last Transport of every chain; the destination is the caller's to choose, and RedirectPolicy refuses a redirect to another host and strips credentials unless the caller allows it
	if err != nil {
		// http.Client.Do returns the last response, its body already closed, when CheckRedirect
		// refuses a redirect. A Transport returns no response with an error.
		return nil, redactURLError(err)
	}

	return resp, nil
}

// closeRequestBody closes req's body when it has one. A Transport closes the request body on every
// return, errors included, and a refusal before the client sends the request has no client to
// close it.
func closeRequestBody(req *http.Request) {
	if req.Body != nil {
		_ = req.Body.Close()
	}
}

// CloseIdleConnections closes the idle connections of the Engine's client, through its
// Transport's CloseIdleConnections when it has one. An http.Client with the Engine as its
// Transport reaches it from its own CloseIdleConnections.
func (e *Engine) CloseIdleConnections() {
	e.client.CloseIdleConnections()
}

// redactURLError replaces the URL of the *url.Error in err's chain with its scheme, host and
// path, so the error's text carries no userinfo, query or fragment, any of which can hold a
// credential. A URL that does not parse, such as one holding a control character, and a URL
// holding the unescaped username net/http writes beside a masked password, are replaced by a
// placeholder. A cause that reports an unparsable Location header, an invalid request header or
// trailer field, a request Upgrade, Transfer-Encoding or Connection header HTTP/2 refuses, a
// malformed response header (a malformed line over HTTP/1, an invalid field name or value or an
// invalid pseudo-header over HTTP/2), an unparsable status line, an unparsable or repeated
// Content-Length, an unsupported or repeated Transfer-Encoding, an invalid HTTP/2 :path or an
// HTTP/2 GOAWAY, whose text quotes the header, the line, the request target or the GOAWAY's debug
// data, is replaced by one that does not. A replacement keeps the cause's Timeout() and its match
// of context.DeadlineExceeded or context.Canceled, which http.Client.Do gives the error of a
// request its Timeout ends. The *url.Error otherwise keeps its cause, which errors.As still finds.
func redactURLError(err error) error {
	var urlErr *url.Error
	if !errors.As(err, &urlErr) {
		return err
	}

	// net/http puts the unparsable Location, userinfo included, and the invalid :path, query
	// included, in the text of the error; its HTTP/2 transport may prefix the latter with "http2: ".
	if urlErr.Err != nil {
		var fixed string

		switch cause := urlErr.Err.Error(); {
		case strings.HasPrefix(cause, "failed to parse Location header"):
			fixed = "httpclient: the redirect's Location header could not be parsed"
		case strings.HasPrefix(strings.TrimPrefix(cause, "http2: "), "invalid request :path"):
			fixed = "httpclient: the request URL is not a valid HTTP/2 request target"
		case quotesConnectionHeader(strings.TrimPrefix(cause, "http2: ")):
			fixed = "httpclient: the request carried a connection-specific header HTTP/2 does not allow"
		case strings.HasPrefix(cause, "net/http: invalid header field"),
			strings.HasPrefix(cause, "net/http: invalid trailer field"):
			// net/http refuses an invalid field of the request before sending it, quoting its name,
			// which the response checks below would report as the response's.
			fixed = "httpclient: the request carried an invalid header field"
		case reportsGoAway(cause):
			fixed = goAwayText
		case strings.Contains(cause, "malformed MIME header"), quotesHTTP2Field(cause):
			// net/textproto quotes the malformed header line, which can be a Location carrying a
			// query or a Set-Cookie carrying a session, and the HTTP/2 transport quotes the name
			// of the invalid field, which is whatever text the server sent.
			fixed = "httpclient: the response carried a malformed header"
		case strings.Contains(cause, "malformed HTTP response "),
			strings.Contains(cause, "malformed HTTP status code "),
			strings.Contains(cause, "malformed HTTP version "):
			// net/http quotes the status line, or the part of it that does not parse, and a server
			// that sends a header first puts a Location or Set-Cookie value there.
			fixed = "httpclient: the response's status line could not be parsed"
		case strings.Contains(cause, "bad Content-Length "),
			strings.Contains(cause, "invalid empty Content-Length "),
			strings.Contains(cause, "multiple Content-Length headers"),
			strings.Contains(cause, "unsupported transfer encoding"),
			strings.Contains(cause, "too many transfer encodings"):
			// net/http quotes the Content-Length or Transfer-Encoding value, which can hold any
			// text the server sent.
			fixed = "httpclient: the response's framing headers could not be parsed"
		}

		if fixed != "" {
			urlErr.Err = replaceCause(urlErr.Err, fixed)
		}
	}

	// net/http masks a password by writing the decoded username beside ":***@", so a username
	// holding '/', '?' or '#' parses into a host and path that are part of the userinfo.
	if strings.Contains(urlErr.URL, ":***@") {
		urlErr.URL = "[unparsable URL redacted]"

		return err
	}

	parsed, parseErr := url.Parse(urlErr.URL)
	if parseErr != nil {
		urlErr.URL = "[unparsable URL redacted]"

		return err
	}

	urlErr.URL = redirectLocation(parsed)

	return err
}

// replaceCause returns an error with the text fixed in place of cause. http.Client.Do wraps the
// error of a request its Timeout ends in one that keeps the text, reports Timeout() true and
// matches context.DeadlineExceeded, so a replacement of a cause that matches
// context.DeadlineExceeded or context.Canceled, or reports Timeout() true, is a *redactedError
// that keeps both; a replacement by errors.New would leave url.Error.Timeout() and errors.Is
// false.
func replaceCause(cause error, fixed string) error {
	replaced := &redactedError{text: fixed}

	var timeout interface{ Timeout() bool }
	if errors.As(cause, &timeout) {
		replaced.timeout = timeout.Timeout()
	}

	for _, sentinel := range []error{context.DeadlineExceeded, context.Canceled} {
		if errors.Is(cause, sentinel) {
			replaced.sentinel = sentinel

			break
		}
	}

	if !replaced.timeout && replaced.sentinel == nil {
		return errors.New(fixed)
	}

	return replaced
}

// A redactedError is a fixed error text in place of a cause that reports a timeout or matches a
// context error. It reports the cause's Timeout() and unwraps to the context error it matches.
type redactedError struct {
	text     string
	timeout  bool
	sentinel error
}

func (e *redactedError) Error() string { return e.text }

// Timeout reports whether the replaced cause reported a timeout.
func (e *redactedError) Timeout() bool { return e.timeout }

// Unwrap returns context.DeadlineExceeded or context.Canceled when the replaced cause matched it,
// and nil otherwise.
func (e *redactedError) Unwrap() error { return e.sentinel }

// quotesConnectionHeader reports whether text is that of the error net/http's HTTP/2 transport
// returns for a request carrying a connection-specific Upgrade, Transfer-Encoding or Connection
// header. It quotes the header's values, which are whatever the caller set.
func quotesConnectionHeader(text string) bool {
	return strings.HasPrefix(text, "invalid Upgrade request header") ||
		strings.HasPrefix(text, "invalid Transfer-Encoding request header") ||
		strings.HasPrefix(text, "invalid Connection request header")
}

// quotesHTTP2Field reports whether text is that of an error net/http's HTTP/2 stack returns for a
// field it refuses in a header or trailer block: an invalid field name, a field value invalid for
// a quoted name, or an unknown pseudo-header. Each quotes the name the peer sent.
func quotesHTTP2Field(text string) bool {
	return strings.Contains(text, "invalid header field name") ||
		strings.Contains(text, "invalid header field value") ||
		strings.Contains(text, "invalid pseudo-header")
}

// goAwayText is the text of the error that replaces an HTTP/2 GOAWAY error.
const goAwayText = "httpclient: the server sent GOAWAY and closed the connection"

// reportsGoAway reports whether text is that of the error net/http's HTTP/2 transport returns when
// the server closes the connection after a GOAWAY frame. It quotes the frame's debug data, which is
// whatever text the server sent.
func reportsGoAway(text string) bool {
	return strings.Contains(text, "server sent GOAWAY and closed the connection")
}

// newEngine returns an Engine over transport that follows redirects as policy decides.
func newEngine(transport *http.Transport, policy RedirectPolicy) *Engine {
	return &Engine{client: &http.Client{
		Transport:     transport,
		CheckRedirect: policy.CheckRedirect,
	}}
}

// defaultDialer returns the dialer of defaultTransport: a 30 second connect timeout and keep-alive.
func defaultDialer() *net.Dialer {
	return &net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
	}
}

// defaultTransport returns a net/http Transport with the settings of http.DefaultTransport. It is
// built here rather than cloned from http.DefaultTransport, which any package can replace with a
// RoundTripper of another type or settings.
func defaultTransport() *http.Transport {
	dialer := defaultDialer()

	return &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		// net/http calls this before its own status check, which reports a refusal by the
		// proxy's reason phrase.
		OnProxyConnectResponse: refuseProxyConnect,
	}
}

// refuseProxyConnect fails a CONNECT the proxy answers with a status other than 200, naming only
// the status.
func refuseProxyConnect(_ context.Context, _ *url.URL, _ *http.Request, connectRes *http.Response) error {
	if connectRes.StatusCode != http.StatusOK {
		return fmt.Errorf("httpclient: the proxy refused CONNECT with status %d", connectRes.StatusCode)
	}

	return nil
}
