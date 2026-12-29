package rest

import (
	"net/http"
	"time"

	"go.vipengele.org/commons/clock"
	"go.vipengele.org/commons/logging"
)

const (
	defaultAPIURL                 = "https://api.github.com"
	defaultTimeout                = 30 * time.Second
	defaultRateLimitCeiling       = time.Minute
	defaultMaxResponseBytes int64 = 32 << 20
)

// An Option adjusts a client New builds.
type Option func(*options)

type options struct {
	apiURL           string
	httpClient       *http.Client
	logger           *logging.Logger
	clock            clock.Clock
	timeout          time.Duration
	rateLimitCeiling time.Duration
	maxResponseBytes int64
	cache            Cache
}

func defaultOptions() options {
	return options{
		apiURL:           defaultAPIURL,
		clock:            clock.System(),
		timeout:          defaultTimeout,
		rateLimitCeiling: defaultRateLimitCeiling,
		maxResponseBytes: defaultMaxResponseBytes,
	}
}

// WithAPIURL sets the URL request paths are appended to, https://api.github.com by default. The URL
// of a GitHub Enterprise Server carries a path, such as https://github.example.com/api/v3. An empty
// apiURL keeps the default.
//
// An http URL would send a credential unencrypted, for anyone on the network path to read. A client with
// one is refused with a *httpclient.ConfigError, unless the host is localhost or a loopback IP address,
// as of a server in a test.
func WithAPIURL(apiURL string) Option {
	return func(o *options) {
		if apiURL != "" {
			o.apiURL = apiURL
		}
	}
}

// WithHTTPClient sends the requests through a copy of client, which is never modified: its
// Transport, Jar and Timeout apply. Its CheckRedirect is asked only about a redirect the client
// would follow itself, and can refuse it. A nil client keeps the default.
func WithHTTPClient(client *http.Client) Option {
	return func(o *options) {
		o.httpClient = client
	}
}

// WithLogger sets the logger that receives one record for each call. A nil logger keeps the default
// of httpclient, logging.Default().
func WithLogger(logger *logging.Logger) Option {
	return func(o *options) {
		o.logger = logger
	}
}

// WithClock sets the clock that times the waits, the timeout and RateLimitError.RetryAt. The
// deadline of a call's context stays on the system clock. A nil c keeps the default, the system
// clock.
func WithClock(c clock.Clock) Option {
	return func(o *options) {
		if c != nil {
			o.clock = c
		}
	}
}

// WithTimeout bounds each attempt of a call, the reading of the response body included, 30 seconds
// by default. The waits between attempts are not part of it. New refuses a d of zero or less.
func WithTimeout(d time.Duration) Option {
	return func(o *options) {
		o.timeout = d
	}
}

// WithRateLimitCeiling sets how long one call may wait, all its waits together, for a rate limit to
// end or for the time a Retry-After names, one minute by default. A call whose next wait would pass
// d returns its error at once. Zero or less turns waiting off: a rate limit returns its error at
// once, and a read that met a 5xx or a 408 is sent again after the ordinary backoff, whatever its
// Retry-After.
func WithRateLimitCeiling(d time.Duration) Option {
	return func(o *options) {
		o.rateLimitCeiling = d
	}
}

// WithMaxResponseBytes caps the body of a successful response, 32 MiB by default. A longer body
// fails the call with a *httpclient.ResponseTooLargeError. New refuses an n of zero or less.
func WithMaxResponseBytes(n int64) Option {
	return func(o *options) {
		o.maxResponseBytes = n
	}
}

// WithCache revalidates reads through cache: a GET sent by Read carries the ETag of the entry for its
// URL, and a 304 to it is answered with the entry. The page of a list that names no next page is
// never stored, and the page at MaxPages is read without the cache. GitHub spares the rate limit
// quota for a 304 only to an authenticated client. A nil cache means none, which is the default.
func WithCache(cache Cache) Option {
	return func(o *options) {
		o.cache = cache
	}
}
