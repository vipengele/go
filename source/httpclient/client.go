package httpclient

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"go.vipengele.org/commons/logging"
)

const (
	defaultMaxResponseBytes      int64 = 10 << 20
	defaultMaxResponseErrorBytes int64 = 64 << 10

	// unlimited is the resolved value of a response cap that is disabled.
	unlimited int64 = -1
)

// A Client sends requests through a chain of Filters to an Engine, resolving each against an
// optional base URL and adding default headers. A Client is immutable: With returns a changed
// copy and leaves the original as it was. It is as safe for concurrent use as its Filters and
// Engine are.
//
// A Client writes one log record for each call that reaches its chain, whichever method sends it,
// to the logger of WithLogger: "http request", or "http request not sent" when no request reached
// the wire. The record is written once the response headers arrive or the call fails, with the
// request's context, and counts in http.sends every request the Filters handed to the Engine.
//
// The record holds the request's path, and its error can quote it, so a credential in a path is
// logged unless the logger's rules find it in text, or WithLogger(logging.Discard()) turns the
// records off.
//
// A Client that logs response bodies (LogConfig.ResponseBody) writes the record when the response
// body is closed instead, with http.elapsed still ending at the response headers. A response whose
// body is never closed then gets no record.
type Client struct {
	cfg config

	baseURL   *url.URL
	header    http.Header
	transport Transport

	// maxResponseBytes and maxResponseErrorBytes are the resolved caps on a response body and on
	// the part of an error response body that is kept; unlimited is no cap.
	maxResponseBytes      int64
	maxResponseErrorBytes int64

	logger *logging.Logger
	// logConfig holds the resolved MaxBodyBytes; unlimited is no cap.
	logConfig LogConfig
}

var (
	_ Transport         = (*Client)(nil)
	_ http.RoundTripper = (*Client)(nil)
)

// An Option adjusts the configuration New and With build a Client from. An Option that cannot be
// applied appends its error to config.errs, and New and With return the first and build nothing.
type Option func(*config)

// config is what a Client is built from; With applies further options to a copy of it.
type config struct {
	baseURL               string
	header                http.Header
	chain                 Chain
	engine                Transport
	engineSet             bool
	maxResponseBytes      int64
	maxResponseErrorBytes int64
	logger                *logging.Logger
	logConfig             LogConfig

	// errs holds the errors the options reported; build returns the first. A clone starts with
	// none, so an option's error never outlives the build it failed.
	errs []error
}

// clone returns a copy of c that shares no slice or map with it. The Engine is shared.
func (c config) clone() config {
	c.header = c.header.Clone()
	c.chain = Chain{filters: slices.Clone(c.chain.filters)}
	c.errs = nil

	return c
}

// WithBaseURL sets the absolute http or https URL that request paths are resolved against. It has
// no userinfo, query or fragment; an empty string means no base URL.
func WithBaseURL(rawURL string) Option {
	return func(c *config) {
		c.baseURL = rawURL
	}
}

// WithHeader sets a header sent with every request, replacing any default header of the same name.
// A Host header is refused: sending any request of the Client returns a *ConfigError for
// "Header"; see Request.Header.
func WithHeader(key, value string) Option {
	return func(c *config) {
		if c.header == nil {
			c.header = http.Header{}
		}

		c.header.Set(key, value)
	}
}

// WithFilter adds f to the chain, replacing a Filter of the same name.
func WithFilter(f Filter) Option {
	return func(c *config) {
		c.chain.Add(f)
	}
}

// WithEngine sets the Transport that ends the chain. Without it a Client uses NewEngine with the
// zero RedirectPolicy.
func WithEngine(engine Transport) Option {
	return func(c *config) {
		c.engine = engine
		c.engineSet = true
	}
}

// WithMaxResponseBytes caps the size of a response body, 10 MiB by default: 0 selects the default
// and a negative n removes the cap.
func WithMaxResponseBytes(n int64) Option {
	return func(c *config) {
		c.maxResponseBytes = resolveCap(n, defaultMaxResponseBytes)
	}
}

// WithMaxResponseErrorBytes caps how much of an error response body is kept, 64 KiB by default:
// 0 selects the default and a negative n removes the cap.
func WithMaxResponseErrorBytes(n int64) Option {
	return func(c *config) {
		c.maxResponseErrorBytes = resolveCap(n, defaultMaxResponseErrorBytes)
	}
}

func resolveCap(n, def int64) int64 {
	switch {
	case n == 0:
		return def
	case n < 0:
		return unlimited
	default:
		return n
	}
}

// New returns a Client configured by opts. It returns a *ConfigError for a base URL that is not
// an absolute http or https URL without userinfo, query and fragment, or for a nil Engine or
// Filter, and a *DuplicateOrderError for Filters that share an order; see Chain.Build.
//
// New installs the execution-context Filter (OrderExecutionContext, 150), which a Filter added
// under that name replaces; a Filter on order 150 under another name makes New return the
// *DuplicateOrderError.
func New(opts ...Option) (*Client, error) {
	cfg := config{
		maxResponseBytes:      defaultMaxResponseBytes,
		maxResponseErrorBytes: defaultMaxResponseErrorBytes,
	}

	return build(cfg, opts)
}

// With returns a Client with opts applied on top of c's configuration. It shares c's Engine and
// its connections and leaves c unchanged. A Filter added under the name of one of c's replaces it.
// It returns the errors New does.
func (c *Client) With(opts ...Option) (*Client, error) {
	return build(c.cfg.clone(), opts)
}

// CloseIdleConnections closes the idle connections of the Engine when it has a
// CloseIdleConnections method, and does nothing otherwise.
func (c *Client) CloseIdleConnections() {
	if closer, ok := c.cfg.engine.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}

// RoundTrip sends req, which the caller built, through the Client's Filters and Engine and returns
// the response with its body unread, for the caller to close. It meets the Transport obligations:
// the request's context bounds the exchange and the request is not modified.
//
// The base URL does not resolve or alter the request, but it is the origin an OAuth2 Filter in the
// Client's chain binds when it has no bound origin of its own; it replaces any base URL the
// request's context carries from an enclosing Client, so a Client used as another's Engine never
// binds the enclosing Client's origin. The default headers and the response size caps are not
// applied, and a status of 400 or above is returned as the Engine returned it, never as a
// *StatusError. RoundTrip records no attributes, so a retrying Filter repeats the request only
// when it is idempotent by itself: a safe method, an Idempotency-Key header, or the Idempotent
// attribute the caller sets in the context with WithAttributes.
//
// net/http stops watching the request's context once it hands over the connection of a 101
// Switching Protocols response, so RoundTrip closes that body when the context ends.
func (c *Client) RoundTrip(req *http.Request) (*http.Response, error) {
	var bound *url.URL
	if c.baseURL != nil {
		b := *c.baseURL
		bound = &b
	}

	ctx := req.Context()

	resp, err := c.transport.RoundTrip(req.WithContext(context.WithValue(ctx, requestBaseURLKey{}, bound)))
	if err == nil && resp.StatusCode == http.StatusSwitchingProtocols && resp.Body != nil {
		resp.Body = closeWhenDone(ctx, resp.Body)
	}

	return resp, err
}

// build applies opts to cfg and returns the Client it describes.
func build(cfg config, opts []Option) (*Client, error) {
	for _, opt := range opts {
		opt(&cfg)
	}

	if len(cfg.errs) > 0 {
		return nil, cfg.errs[0]
	}

	base, err := parseBaseURL(cfg.baseURL)
	if err != nil {
		return nil, err
	}

	if !cfg.engineSet {
		cfg.engine = NewEngine(RedirectPolicy{})
		cfg.engineSet = true
	}

	chain := Chain{filters: slices.Clone(cfg.chain.filters)}
	if !slices.ContainsFunc(chain.filters, func(f Filter) bool {
		return f != nil && f.Name() == executionContextFilterName
	}) {
		chain.Add(executionContextFilter())
	}

	// Build refuses a nil Engine, which the probe would hide.
	engine := cfg.engine
	if !isNilTransport(engine) {
		engine = probeSends(engine)
	}

	transport, err := chain.Build(engine)
	if err != nil {
		return nil, err
	}

	logger := cfg.logger
	if logger == nil {
		logger = logging.Default()
	}

	logConfig := cfg.logConfig
	logConfig.MaxBodyBytes = resolveCap(logConfig.MaxBodyBytes, defaultMaxLogBodyBytes)

	return &Client{
		cfg:                   cfg,
		baseURL:               base,
		header:                cfg.header,
		transport:             logCalls(logger, logConfig, transport),
		maxResponseBytes:      cfg.maxResponseBytes,
		maxResponseErrorBytes: cfg.maxResponseErrorBytes,
		logger:                logger,
		logConfig:             logConfig,
	}, nil
}

// parseBaseURL returns the parsed base URL, nil for an empty one, or a *ConfigError.
func parseBaseURL(raw string) (*url.URL, error) {
	if raw == "" {
		return nil, nil //nolint:nilnil // no base URL is not an error
	}

	refuse := func(reason string) error {
		return &ConfigError{Field: "BaseURL", Reason: reason}
	}

	u, err := url.Parse(raw)
	if err != nil {
		return nil, refuse("is not a valid URL")
	}

	switch {
	case u.Scheme != "http" && u.Scheme != "https":
		return nil, refuse(fmt.Sprintf("scheme %q is not http or https", u.Scheme))
	case u.Hostname() == "":
		return nil, refuse("has no host")
	case u.User != nil:
		return nil, refuse("carries userinfo")
	case u.RawQuery != "" || u.ForceQuery:
		return nil, refuse("carries a query")
	case u.Fragment != "" || strings.Contains(raw, "#"):
		return nil, refuse("carries a fragment")
	}

	return u, nil
}
