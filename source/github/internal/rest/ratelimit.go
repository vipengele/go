package rest

import (
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"go.vipengele.org/httpclient"
)

const (
	// unnamedWait is the wait after the first rate limit of a call when it names no time.
	unnamedWait = time.Minute
	// minTimedWait is the shortest wait for a named time. Such times have a resolution of one second,
	// so one already reached would otherwise spend every attempt at once.
	minTimedWait = time.Second
)

// call is the state of one call. The retry Filter hands the classifier nothing of a call but its
// request, so it travels in the request's context.
type call struct {
	method string
	path   string
	reads  bool
	// download makes the call a download, which decideDownload settles.
	download bool
	// writerFailed reports that the error of a download is one of the writer it copies to.
	writerFailed bool
	// authenticated reports whether the request is sent with credentials.
	authenticated bool
	// handlesNotModified makes a 304 a response rather than an error.
	handlesNotModified bool
	// graphQL makes a 200 whose errors report a rate limit a rate limit.
	graphQL bool
	// cacheable lets the answer be revalidated through the Cache.
	cacheable bool
	// paginated keeps an answer that names no next page out of the Cache.
	paginated bool
	// maxResponseBytes is the Request's own cap on the body, or zero.
	maxResponseBytes int64
	// url is the Cache key of a cacheable call, and empty for any other.
	url string
	// cached is the entry the request is conditional on, nil when it is on none. It makes a 304 a
	// response.
	cached *CachedResponse

	// rateLimits is how many rate limits the call has met, whether or not they named a time.
	rateLimits int
	// waited is the sum of the waits counted against the ceiling.
	waited time.Duration
	// body and err are what the latest answer comes to: its body, or the error the call returns.
	body []byte
	err  error
}

type callKey struct{}

// classify settles what the attempt o comes to and whether the request is sent again. It reads the
// body here, inside the attempt, so that a body lost on the way counts as a lost connection.
//
// A write is sent again only after a rate limit, which GitHub answers without doing the work. After
// any other failure it may have been done, and is reported.
func (c *Client) classify(o httpclient.RetryOutcome) (httpclient.RetryDecision, bool) {
	call := o.Request.Context().Value(callKey{}).(*call)
	if call.download {
		return c.decideDownload(o, call), true
	}

	return c.decide(o, call), true
}

func (c *Client) decide(o httpclient.RetryOutcome, call *call) httpclient.RetryDecision {
	if o.Err != nil {
		var refused *redirectRefusedError
		if errors.As(o.Err, &refused) {
			return httpclient.DoNotRetry()
		}

		return call.retryRead()
	}

	code, header, now := o.Response.StatusCode, o.Response.Header, c.clock.Now()

	if code < http.StatusMultipleChoices || code == http.StatusNotModified && (call.handlesNotModified || call.cached != nil) {
		limit := c.maxResponseBytes
		if call.maxResponseBytes > 0 {
			limit = min(limit, call.maxResponseBytes)
		}

		body, err := o.Body(limit + 1)
		if err != nil {
			call.err = call.failed(err)

			return call.retryRead()
		}

		call.body, call.err = body, nil
		if int64(len(body)) > limit {
			call.err = call.failed(&httpclient.ResponseTooLargeError{Limit: limit})

			return httpclient.DoNotRetry()
		}

		if call.graphQL && code == http.StatusOK && reportsRateLimit(body) {
			return c.limited(call, rateLimit(newStatusError(call.method, call.path, code, body), header, now, call.rateLimits), now)
		}

		return httpclient.DoNotRetry()
	}

	// The status is the error, so a body that fails to read is used as far as it goes.
	body, _ := o.Body(maxErrorBytes)

	return c.refused(call, newStatusError(call.method, call.path, code, body), header, now)
}

// refused makes status, an answer received at now with the headers header, the error of call, and
// returns whether the request is sent again.
func (c *Client) refused(call *call, status *StatusError, header http.Header, now time.Time) httpclient.RetryDecision {
	code := status.StatusCode
	call.err = status

	if limit := rateLimit(status, header, now, call.rateLimits); limit != nil {
		return c.limited(call, limit, now)
	}

	switch {
	case code == http.StatusUnauthorized && call.authenticated:
		call.err = &TokenRejectedError{Status: status}
	case code >= http.StatusInternalServerError, code == http.StatusRequestTimeout:
		if d, ok := retryAfter(header, now); ok && call.reads && c.rateLimitCeiling > 0 {
			return c.wait(call, d)
		}

		return call.retryRead()
	}

	return httpclient.DoNotRetry()
}

// limited makes limit, which an answer received at now reports, the error of call, and returns the
// decision to wait it out.
func (c *Client) limited(call *call, limit *RateLimitError, now time.Time) httpclient.RetryDecision {
	call.rateLimits++
	limit.Authenticated = call.authenticated
	call.err = limit

	return c.wait(call, limit.RetryAt.Sub(now))
}

// retryRead returns the decision after an attempt whose work may have been done.
func (c *call) retryRead() httpclient.RetryDecision {
	if !c.reads {
		return httpclient.DoNotRetry()
	}

	return httpclient.RetryWithBackoff()
}

// wait returns the decision to send call's request again after d, or not at all when d would take the
// waits of the call past the ceiling. The retry Filter compares d with the context's deadline.
func (c *Client) wait(call *call, d time.Duration) httpclient.RetryDecision {
	if c.rateLimitCeiling <= 0 || d > c.rateLimitCeiling-call.waited {
		return httpclient.DoNotRetry()
	}

	call.waited += d

	return httpclient.RetryAfter(d)
}

// rateLimit returns the rate limit an answer reports, or nil when it reports none. met is how many
// rate limits the call met before this one: unnamedWait doubles with each. A 5xx is never one,
// whatever its Retry-After: the work may have been done. A 200 is always one, so the caller hands in
// only one whose GraphQL errors report it.
func rateLimit(status *StatusError, header http.Header, now time.Time, met int) *RateLimitError {
	switch status.StatusCode {
	case http.StatusOK, http.StatusForbidden, http.StatusTooManyRequests:
	default:
		return nil
	}

	limit, _ := strconv.Atoi(header.Get("X-RateLimit-Limit"))
	remaining, err := strconv.Atoi(header.Get("X-RateLimit-Remaining"))
	spent := err == nil && remaining == 0
	named := strings.Contains(strings.ToLower(status.Message), "secondary rate limit")
	wait, timed := retryAfter(header, now)

	if status.StatusCode == http.StatusForbidden && !timed && !spent && !named {
		return nil
	}

	if !timed && spent {
		if unix, err := strconv.ParseInt(header.Get("X-RateLimit-Reset"), 10, 64); err == nil {
			// time.Unix wraps around to the past for the largest values.
			at := time.Unix(min(unix, math.MaxInt64/int64(time.Second)), 0)
			wait, timed = waitUntil(at, header, now), true
		}
	}

	if !timed {
		wait = unnamedWait << met
	}

	status.rateLimited = true

	return &RateLimitError{
		RetryAt:   now.Add(wait).UTC(),
		Limit:     limit,
		Remaining: remaining,
		Secondary: named || !spent,
		Status:    status,
	}
}

// retryAfter returns the wait the Retry-After of h names, in seconds or as an HTTP date, and false
// when h has none that parses. Seconds are used as given, 0 included.
func retryAfter(h http.Header, now time.Time) (time.Duration, bool) {
	value := strings.TrimSpace(h.Get("Retry-After"))

	// ParseUint returns the largest value with ErrRange, which it reports only for a run of digits.
	secs, err := strconv.ParseUint(value, 10, 64)
	if err == nil || errors.Is(err, strconv.ErrRange) {
		return time.Duration(min(secs, math.MaxInt64/uint64(time.Second))) * time.Second, true
	}

	at, err := http.ParseTime(value)

	return waitUntil(at, h, now), err == nil
}

// waitUntil returns the wait until at, a time on GitHub's clock that the answer with the headers h
// names. It counts from the Date of h, which is on the same clock, so that the skew of the local one
// does not change the wait. Without a Date that parses it counts from now, the local time.
func waitUntil(at time.Time, h http.Header, now time.Time) time.Duration {
	if date, err := http.ParseTime(h.Get("Date")); err == nil {
		now = date
	}

	return max(at.Sub(now), minTimedWait)
}
