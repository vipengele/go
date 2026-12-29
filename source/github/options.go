package github

import (
	"net/http"
	"time"

	"go.vipengele.org/commons/clock"
	"go.vipengele.org/commons/logging"
	"go.vipengele.org/github/internal/rest"
)

// An Option adjusts a client NewClient or NewReadClient builds.
type Option = rest.Option

// ListOptions says how a list is read. A list call reads every page or fails. A list that changes
// between two pages can miss or repeat an item; where GitHub gives a total_count, a number of items
// that does not match it fails the call. PageSize is how many items one request asks for, 100 when
// zero, and MaxPages how many pages the call reads before it fails with a *PageLimitError, 40 when
// zero; a list with a total_count that needs more pages fails on the first one. A call refuses a
// field below zero, and a PageSize above 100, the most GitHub answers, before anything is sent.
type ListOptions = rest.ListOptions

// A Cache holds the answers a client revalidates, each under the URL it was read from, query
// included. Get returns the entry of a URL, false when it has none or fails to load it, and Put
// replaces it; the call whose answer is put succeeds when Put fails.
//
// One cache belongs to one credential: an entry is per URL and holds whatever the token could see, so
// a client with another credential would be handed it. A Cache must be safe for concurrent use.
type Cache = rest.Cache

// A CachedResponse is what a Cache holds of an answer: its ETag, its Link header and its body. An
// entry with an empty ETag is not revalidated. A client shares no body slice with its callers or its
// Cache: it copies the one it hands to Put and the one it takes from Get.
type CachedResponse = rest.CachedResponse

// WithAPIURL sets the URL request paths are appended to, https://api.github.com by default. The URL
// of a GitHub Enterprise Server carries a path, such as https://github.example.com/api/v3. An empty
// apiURL keeps the default.
//
// An http URL would send a credential unencrypted, for anyone on the network path to read. A client with
// one is refused with a *httpclient.ConfigError, unless the host is localhost or a loopback IP address,
// as of a server in a test.
func WithAPIURL(apiURL string) Option { return rest.WithAPIURL(apiURL) }

// WithWebURL sets the URL web page paths are appended to, https://github.com by default. The pages of
// a GitHub Enterprise Server are on its own URL, which WithAPIURL does not set. An empty webURL keeps
// the default. A client whose API URL is not the default asks for no web page unless webURL is set:
// the call fails with nothing sent, since the default would hand the names to github.com.
func WithWebURL(webURL string) Option { return rest.WithWebURL(webURL) }

// WithHTTPClient sends the requests through a copy of client, which is never modified: its
// Transport, Jar and Timeout apply, except that a web page is asked for and a file downloaded
// without the Jar. Its CheckRedirect is asked only about a redirect the client would follow itself,
// and can refuse it. A nil client keeps the default.
//
// The Transport must add no credential: web pages and downloads go through it to hosts other than the
// API's. A caller authenticates with a Credential, which keeps to the API origin.
func WithHTTPClient(client *http.Client) Option { return rest.WithHTTPClient(client) }

// WithLogger sets the logger that receives one record for each call, that of a web page included. A
// download writes no record, to this logger or any other. A nil logger keeps the default of
// httpclient, logging.Default().
func WithLogger(logger *logging.Logger) Option { return rest.WithLogger(logger) }

// WithClock sets the clock that times the waits, the timeout and RateLimitError.RetryAt. The
// deadline of a call's context stays on the system clock. A nil c keeps the default, the system
// clock.
func WithClock(c clock.Clock) Option { return rest.WithClock(c) }

// WithTimeout bounds each attempt of a call, the reading of the response body included, 30 seconds
// by default. The waits between attempts are not part of it. It bounds the request for a web page
// too, and not a download, whose bound is DownloadOptions.Timeout. The constructors refuse a d of
// zero or less.
func WithTimeout(d time.Duration) Option { return rest.WithTimeout(d) }

// WithRateLimitCeiling sets how long one call may wait, all its waits together, for a rate limit to
// end or for the time a Retry-After names, one minute by default. A call whose next wait would pass
// d returns its error at once. Zero or less turns waiting off: a rate limit returns its error at
// once, and a read that met a 5xx or a 408 is sent again after the ordinary backoff, whatever its
// Retry-After.
func WithRateLimitCeiling(d time.Duration) Option { return rest.WithRateLimitCeiling(d) }

// WithMaxResponseBytes caps the body of a successful response, 32 MiB by default. A longer body
// fails the call with a *httpclient.ResponseTooLargeError. The constructors refuse an n of zero or
// less.
func WithMaxResponseBytes(n int64) Option { return rest.WithMaxResponseBytes(n) }

// WithCache revalidates reads through cache. A GET that reads carries the ETag of the entry for its
// URL, and a 304 to it returns the cached answer as a 200 is returned. A write and a GraphQL query
// do not touch the cache. The page of a list that names no next page is never stored, and the page at
// MaxPages is read without the cache, so each read of a list asks for its end anew. GitHub spares the
// rate limit quota for a 304 only to an authenticated client; an anonymous one saves transfer alone. A nil cache means none, which is the
// default.
func WithCache(cache Cache) Option { return rest.WithCache(cache) }
