// Package rest sends requests to GitHub's REST and GraphQL APIs, asks for its web pages and downloads
// files.
// For the APIs it sets the headers GitHub asks for, waits out rate limits, sends again what may be
// sent again, and returns a refusal as a typed error (ADR-0101).
//
// Every request of the module is sent here.
package rest

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"

	"go.vipengele.org/commons/clock"
	"go.vipengele.org/httpclient"
	"go.vipengele.org/resilience"
)

const (
	accept     = "application/vnd.github+json"
	apiVersion = "2022-11-28"

	// maxErrorBytes is how much of the body of an error answer is read.
	maxErrorBytes = 64 << 10

	maxAttempts    = 3
	initialBackoff = 500 * time.Millisecond
	maxBackoff     = 5 * time.Second
)

// A Client sends requests to one API URL with one set of credentials. It is safe for concurrent use.
type Client struct {
	http             *httpclient.Client
	apiURL           string
	web              *web
	downloads        *httpclient.Client
	authenticated    bool
	clock            clock.Clock
	rateLimitCeiling time.Duration
	maxResponseBytes int64
	cache            Cache
}

// A Request is one request to the API. It does not say whether it reads or writes: Read and Write do.
type Request struct {
	Method string
	// Path is a path below the API URL, or an absolute URL on its origin such as a Link header names.
	// Either may hold a query.
	Path string
	// Query is added to the query of Path.
	Query url.Values
	// Header is added to the headers every request carries, replacing one of the same name. A
	// name is matched whatever its case, and its values are sent as one, joined by commas.
	Header http.Header
	// Body is sent as JSON. Nil sends no body.
	Body any
	// HandlesNotModified makes a 304 a Response. Without it a 304 is a *StatusError.
	HandlesNotModified bool
	// MaxResponseBytes caps the body of a successful response of this request where it is below the
	// cap of the Client, which alone applies when it is zero.
	MaxResponseBytes int64

	// graphQL has the errors of a 200 looked at for a rate limit.
	graphQL bool
	// paginated marks a page of a list, which is cached only when it names a next page.
	paginated bool
	// uncached keeps a read out of the Cache: no condition is sent and nothing is stored.
	uncached bool
}

// A Response is an answer with a status below 300, or a 304 the Request handles, read whole.
type Response struct {
	StatusCode int
	Header     http.Header
	Body       []byte
}

// APIURL returns the URL a Client built with opts appends request paths to, without a trailing
// slash.
func APIURL(opts ...Option) string {
	return resolve(opts).apiURL
}

// Clock returns the clock a Client built with opts reads.
func Clock(opts ...Option) clock.Clock {
	return resolve(opts).clock
}

func resolve(opts []Option) options {
	o := defaultOptions()
	for _, opt := range opts {
		opt(&o)
	}

	o.apiURL = strings.TrimRight(o.apiURL, "/")
	o.webURL = strings.TrimRight(o.webURL, "/")

	return o
}

// unencrypted reports whether a request to apiURL crosses a network over http. It reports false for a
// URL that does not parse, which httpclient refuses.
func unencrypted(apiURL string) bool {
	u, err := url.Parse(apiURL)
	if err != nil || u.Scheme != "http" || strings.EqualFold(u.Hostname(), "localhost") {
		return false
	}

	ip, err := netip.ParseAddr(u.Hostname())

	return err != nil || !ip.IsLoopback()
}

// New returns a Client that names itself userAgent, which GitHub requires and New refuses empty.
// credentials is the Filter that authenticates each request; nil sends requests without credentials.
// Neither the credentials nor the API URL comes from the environment; the proxy does, unless
// WithHTTPClient sets a Transport. Credentials on an http API URL are a *httpclient.ConfigError, unless
// its host is localhost or a loopback IP address.
func New(userAgent string, credentials httpclient.Filter, opts ...Option) (*Client, error) {
	o := resolve(opts)

	switch {
	case userAgent == "":
		return nil, errors.New("github: the user agent is empty")
	case o.apiURL == "":
		// httpclient takes an empty base URL as none, and then sends a request to any origin.
		return nil, errors.New("github: the API URL names no origin")
	case o.webURL == "":
		return nil, errors.New("github: the web URL names no origin")
	case o.maxResponseBytes <= 0:
		return nil, fmt.Errorf("github: the response cap of %d bytes is not positive", o.maxResponseBytes)
	case credentials != nil && unencrypted(o.apiURL):
		return nil, fmt.Errorf("github: %w", &httpclient.ConfigError{
			Field:  "BaseURL",
			Reason: "would send the credential unencrypted: http is only for localhost or a loopback IP address",
		})
	}

	c := &Client{
		apiURL:           o.apiURL,
		authenticated:    credentials != nil,
		clock:            o.clock,
		cache:            o.cache,
		rateLimitCeiling: o.rateLimitCeiling,
		// One byte past the cap is read, to tell a body that passes it.
		maxResponseBytes: min(o.maxResponseBytes, math.MaxInt64-1),
	}

	retry, err := c.retryFilter(c.classify)
	if err != nil {
		return nil, fmt.Errorf("github: %w", err)
	}

	timeout, err := timeoutFilter(o)
	if err != nil {
		return nil, fmt.Errorf("github: %w", err)
	}

	httpOpts := []httpclient.Option{
		httpclient.WithBaseURL(o.apiURL),
		httpclient.WithHeader("User-Agent", userAgent),
		httpclient.WithHeader("Accept", accept),
		httpclient.WithHeader("X-GitHub-Api-Version", apiVersion),
		httpclient.WithEngine(newEngine(o.httpClient)),
		httpclient.WithFilter(retry),
		httpclient.WithFilter(timeout),
		// classify caps what it reads, by the status.
		httpclient.WithMaxResponseBytes(-1),
	}
	if o.logger != nil {
		httpOpts = append(httpOpts, httpclient.WithLogger(o.logger))
	}

	if credentials != nil {
		httpOpts = append(httpOpts, httpclient.WithFilter(credentials))
	}

	if o.cache != nil {
		httpOpts = append(httpOpts, httpclient.WithFilter(cacheFilter(o.cache)))
	}

	c.http, err = httpclient.New(httpOpts...)
	if err != nil {
		return nil, fmt.Errorf("github: %w", err)
	}

	c.web, err = newWeb(userAgent, o, timeout)
	if err != nil {
		return nil, fmt.Errorf("github: %w", err)
	}

	c.downloads, err = c.newDownloads(userAgent, o.httpClient)
	if err != nil {
		return nil, fmt.Errorf("github: %w", err)
	}

	return c, nil
}

// retryFilter returns the Filter that sends a request again as classify decides.
func (c *Client) retryFilter(classify func(httpclient.RetryOutcome) (httpclient.RetryDecision, bool)) (httpclient.Filter, error) {
	backoff, err := resilience.ExponentialBackoff(initialBackoff, 2, maxBackoff)
	if err != nil {
		return nil, err
	}

	policy, err := resilience.NewRetry("github", resilience.RetryConfig{MaxAttempts: maxAttempts, Backoff: backoff},
		resilience.WithClock(c.clock))
	if err != nil {
		return nil, err
	}

	// The ceiling of the Filter bounds each wait alone; c.wait bounds the sum.
	return httpclient.RetryFilter(policy, httpclient.WithRetryClassifier(classify), httpclient.WithRetryAfterCeiling(-1))
}

func timeoutFilter(o options) (httpclient.Filter, error) {
	policy, err := resilience.NewTimeout("github", o.timeout, resilience.WithClock(o.clock))
	if err != nil {
		return nil, err
	}

	return httpclient.TimeoutFilter(policy)
}

// Read sends r, a request that changes nothing at GitHub whatever its method: a GraphQL query is a
// read sent by POST. It is sent again after a rate limit, a 5xx, a 408, a timeout or a lost connection.
func (c *Client) Read(ctx context.Context, r Request) (*Response, error) {
	return c.send(ctx, r, true)
}

// Write sends r, a request that may change something at GitHub. It is sent again only after a rate
// limit: after any other failure the change may have been made.
func (c *Client) Write(ctx context.Context, r Request) (*Response, error) {
	return c.send(ctx, r, false)
}

func (c *Client) send(ctx context.Context, r Request, reads bool) (*Response, error) {
	call := &call{
		method:             r.Method,
		path:               requestPath(c.apiURL, r.Path),
		reads:              reads,
		authenticated:      c.authenticated,
		handlesNotModified: r.HandlesNotModified,
		graphQL:            r.graphQL,
		paginated:          r.paginated,
		maxResponseBytes:   r.MaxResponseBytes,
		// A request that handles a 304 manages its conditions itself.
		cacheable: reads && r.Method == http.MethodGet && !r.HandlesNotModified && !r.uncached,
	}

	req := c.http.Request(r.Method, r.Path)

	for key, values := range r.Query {
		for _, value := range values {
			req = req.Query(key, value)
		}
	}

	// httpclient's Header replaces the value of a name, so the values of one go in a single call.
	header := http.Header{}
	for _, key := range slices.Sorted(maps.Keys(r.Header)) {
		name := http.CanonicalHeaderKey(key)
		header[name] = append(header[name], r.Header[key]...)
	}

	for key, values := range header {
		req = req.Header(key, strings.Join(values, ", "))
	}

	if r.Body != nil {
		req = req.BodyJSON(r.Body)
	}

	resp, err := req.Response(context.WithValue(ctx, callKey{}, call))
	if err != nil {
		return nil, call.failed(err)
	}

	// classify has read the body and settled what the answer comes to.
	_ = resp.Body.Close()

	if call.err != nil {
		return nil, call.err
	}

	return c.cachedAnswer(ctx, call, &Response{StatusCode: resp.StatusCode, Header: resp.Header, Body: call.body}), nil
}

// requestPath returns the path of a request below apiURL, without its query. raw is a Request.Path.
func requestPath(apiURL, raw string) string {
	path, _, _ := strings.Cut(raw, "?")

	// An absolute URL can spell the origin of apiURL in another way, so only the paths are compared.
	u, err := url.Parse(path)
	if err != nil || u.Host == "" {
		return path
	}

	path = u.EscapedPath()
	if base, err := url.Parse(apiURL); err == nil {
		path = strings.TrimPrefix(path, base.EscapedPath())
	}

	return path
}

// failed returns err, which left the call without a usable answer, named by the request.
func (c *call) failed(err error) error {
	return fmt.Errorf("github: %s %s: %w", c.method, c.path, err)
}
