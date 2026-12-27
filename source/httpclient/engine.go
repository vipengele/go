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
// http.Client, it follows redirects under its own rule, and the outer client's CheckRedirect
// never sees them. A caller who wants the outer client to decide uses NewEngineWithRedirects, or
// NewClientEngine with a client, with a CheckRedirect that returns http.ErrUseLastResponse: the
// Engine then returns the 3xx response itself, and the outer client follows it under its own
// CheckRedirect. The CheckRedirect that returns http.ErrUseLastResponse closes the request body,
// because net/http builds the replay body of a 307 or 308 before it calls CheckRedirect and returns
// the last response without closing that body:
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
// returns a nil response. A returned *url.Error names the URL as net/http gives it, query included and
// a password masked, and its cause quotes no header, trailer, status line or GOAWAY debug data.
//
// The redaction covers the error RoundTrip returns and nothing beyond it. An error a read of the
// response Body returns, such as net/http's error for a malformed trailer or for an HTTP/2 GOAWAY,
// can quote what the server sent; the owning terminals of Request redact it, and a caller reading
// the Body itself redacts it.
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

// NewEngineWithRedirects returns the Engine NewEngine returns, with its transport, limits and proxy
// redaction, that follows redirects as check decides. check has the signature and the meaning of
// http.Client's CheckRedirect field, and is called concurrently when requests are sent
// concurrently.
//
// check replaces RedirectPolicy whole: the removal of credential headers and of the Referer, the
// emptying of Host, the refusals of another host, of a downgrade from https and of a replayed body,
// trailers included, and the limit on the number of redirects. net/http sets no limit of its own
// under a CheckRedirect. It forwards credential headers, such as Authorization and Cookie, to a
// subdomain, to another port and from https to http on the same hostname, and X-Amz-Security-Token
// to every host. A rule that does not end by calling RedirectPolicy.CheckRedirect takes all of that
// on itself. This one follows redirects within the original request's scheme and host, and leaves
// the rest of the decision to the policy:
//
//	func(req *http.Request, via []*http.Request) error {
//		if from := via[0].URL; req.URL.Scheme != from.Scheme || req.URL.Host != from.Host {
//			if req.Body != nil {
//				_ = req.Body.Close()
//			}
//
//			return http.ErrUseLastResponse
//		}
//
//		return httpclient.RedirectPolicy{}.CheckRedirect(req, via)
//	}
//
// http.ErrUseLastResponse returns the 3xx response unfollowed. A rule that returns it closes
// req.Body first when there is one, as the Engine type describes. Any other error fails the request,
// wrapped in a *url.Error. The retry Filter knows only RedirectPolicy's errors as refusals of a
// redirect, so it may send again, by its usual rules, a request an error of check's own failed.
//
// NewEngineWithRedirects panics when check is nil: net/http would apply its own rule, which
// forwards credentials more widely than RedirectPolicy does.
func NewEngineWithRedirects(check func(req *http.Request, via []*http.Request) error) *Engine {
	if check == nil {
		panic("httpclient: NewEngineWithRedirects called with a nil check")
	}

	return NewClientEngine(&http.Client{Transport: defaultTransport(), CheckRedirect: check})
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
		return nil, redactSendError(ctx, err)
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

// redactSendError replaces the cause of the *url.Error in err's chain with the one fixedCause
// gives, when its text quotes what a header, a trailer, a status line or a GOAWAY held, any of which
// can hold a credential. The *url.Error otherwise keeps its cause, which errors.As still finds.
//
// ctx is the context of the send err failed. The replacement of a cause the caller ended ctx with also
// matches ctx.Err(): the cause leaves the chain here, and with it all that tells a circuit breaker
// above the caller's cancellation from a failure of the host.
func redactSendError(ctx context.Context, err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		if fixed := fixedCause(urlErr.Err); fixed != nil {
			if endedByCaller(ctx, urlErr.Err) {
				fixed.sentinel = errors.Join(fixed.sentinel, ctx.Err())
			}

			urlErr.Err = fixed
		}
	}

	return err
}

// fixedCause returns the error that replaces cause, the cause of a *url.Error, or nil when cause is
// kept. A cause is replaced when it reports an invalid request header or trailer field, a request
// Upgrade, Transfer-Encoding or Connection header HTTP/2 refuses, a malformed response header (a
// malformed line over HTTP/1, an invalid field name or value or an invalid pseudo-header over
// HTTP/2), an unparsable status line, an unparsable or repeated Content-Length, an unsupported or
// repeated Transfer-Encoding or an HTTP/2 GOAWAY: its text quotes the header, the line or the
// GOAWAY's debug data. A replacement keeps the cause's Timeout() and its matches of
// context.DeadlineExceeded and context.Canceled, which http.Client.Do gives the error of a request
// its Timeout ends.
func fixedCause(cause error) *redactedError {
	if cause == nil {
		return nil
	}

	switch text := cause.Error(); {
	case quotesConnectionHeader(strings.TrimPrefix(text, "http2: ")):
		return replaceCause(cause, "httpclient: the request carried a connection-specific header HTTP/2 does not allow")
	case strings.HasPrefix(text, "net/http: invalid header field"),
		strings.HasPrefix(text, "net/http: invalid trailer field"):
		// net/http refuses an invalid field of the request before sending it, quoting its name,
		// which the response checks below would report as the response's.
		return replaceCause(cause, "httpclient: the request carried an invalid header field")
	case reportsGoAway(text):
		return replaceCause(cause, goAwayText)
	case strings.Contains(text, "malformed MIME header"), quotesHTTP2Field(text):
		// net/textproto quotes the malformed header line, which can be a Set-Cookie carrying a
		// session, and the HTTP/2 transport quotes the name of the invalid field, which is whatever
		// text the server sent.
		return replaceCause(cause, "httpclient: the response carried a malformed header")
	case strings.Contains(text, "malformed HTTP response "),
		strings.Contains(text, "malformed HTTP status code "),
		strings.Contains(text, "malformed HTTP version "):
		// net/http quotes the status line, or the part of it that does not parse, and a server
		// that sends a header first puts a Set-Cookie value there.
		return replaceCause(cause, "httpclient: the response's status line could not be parsed")
	case strings.Contains(text, "bad Content-Length "),
		strings.Contains(text, "invalid empty Content-Length "),
		strings.Contains(text, "multiple Content-Length headers"),
		strings.Contains(text, "unsupported transfer encoding"),
		strings.Contains(text, "too many transfer encodings"):
		// net/http quotes the Content-Length or Transfer-Encoding value, which can hold any
		// text the server sent.
		return replaceCause(cause, "httpclient: the response's framing headers could not be parsed")
	}

	return nil
}

// replaceCause returns an error with the text fixed in place of cause. http.Client.Do wraps the
// error of a request its Timeout ends in one that keeps the text, reports Timeout() true and
// matches context.DeadlineExceeded, so the replacement keeps cause's Timeout() and its matches of
// context.DeadlineExceeded and context.Canceled; without them url.Error.Timeout() and errors.Is
// answer false. It keeps both matches when cause has both, as a replacement replaced again can.
func replaceCause(cause error, fixed string) *redactedError {
	replaced := &redactedError{text: fixed}

	var timeout interface{ Timeout() bool }
	if errors.As(cause, &timeout) {
		replaced.timeout = timeout.Timeout()
	}

	for _, sentinel := range []error{context.DeadlineExceeded, context.Canceled} {
		if errors.Is(cause, sentinel) {
			replaced.sentinel = errors.Join(replaced.sentinel, sentinel)
		}
	}

	return replaced
}

// A redactedError is a fixed error text in place of a cause that can quote what it must not. It
// reports the cause's Timeout() and unwraps to the context errors it matches, never to the cause.
type redactedError struct {
	text     string
	timeout  bool
	sentinel error
}

func (e *redactedError) Error() string { return e.text }

// Timeout reports whether the replaced cause reported a timeout.
func (e *redactedError) Timeout() bool { return e.timeout }

// Unwrap returns an error matching each of context.DeadlineExceeded and context.Canceled that the
// replaced cause matched, and the error of the send's context when the caller ended it with that
// cause. It returns nil when there is none.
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
