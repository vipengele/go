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

// unnamedWait is the wait after the first rate limit of a call when it names no time still to come.
const unnamedWait = time.Minute

// call is the state of one call. The retry Filter hands the classifier nothing of a call but its
// request, so it travels in the request's context.
type call struct {
	method string
	path   string
	reads  bool
	// handlesNotModified makes a 304 a response rather than an error.
	handlesNotModified bool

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

	if o.Err != nil {
		var refused *redirectRefusedError
		if errors.As(o.Err, &refused) {
			return httpclient.DoNotRetry(), true
		}

		return call.retryRead(), true
	}

	code, header, now := o.Response.StatusCode, o.Response.Header, c.clock.Now()

	if code < http.StatusMultipleChoices || code == http.StatusNotModified && call.handlesNotModified {
		body, err := o.Body(c.maxResponseBytes + 1)
		if err != nil {
			call.err = call.failed(err)

			return call.retryRead(), true
		}

		call.body, call.err = body, nil
		if int64(len(body)) > c.maxResponseBytes {
			call.err = call.failed(&httpclient.ResponseTooLargeError{Limit: c.maxResponseBytes})
		}

		return httpclient.DoNotRetry(), true
	}

	// The status is the error, so a body that fails to read is used as far as it goes.
	body, _ := o.Body(maxErrorBytes)
	status := newStatusError(call.method, call.path, code, body)
	call.err = status

	if limit := rateLimit(status, header, now, call.rateLimits); limit != nil {
		call.rateLimits++
		limit.Authenticated = c.authenticated
		call.err = limit

		return c.wait(call, limit.RetryAt.Sub(now)), true
	}

	switch {
	case code == http.StatusUnauthorized && c.authenticated:
		call.err = &TokenRejectedError{Status: status}
	case code >= http.StatusInternalServerError, code == http.StatusRequestTimeout:
		if at, ok := retryAfter(header, now); ok && call.reads {
			return c.wait(call, at.Sub(now)), true
		}

		return call.retryRead(), true
	}

	return httpclient.DoNotRetry(), true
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
	d = max(d, 0)
	if c.rateLimitCeiling <= 0 || d > c.rateLimitCeiling-call.waited {
		return httpclient.DoNotRetry()
	}

	call.waited += d

	return httpclient.RetryAfter(d)
}

// rateLimit returns the rate limit an answer reports, or nil when it reports none. met is how many
// rate limits the call met before this one: unnamedWait doubles with each. A 5xx is never one,
// whatever its Retry-After: the work may have been done.
func rateLimit(status *StatusError, header http.Header, now time.Time, met int) *RateLimitError {
	if status.StatusCode != http.StatusForbidden && status.StatusCode != http.StatusTooManyRequests {
		return nil
	}

	limit, _ := strconv.Atoi(header.Get("X-RateLimit-Limit"))
	remaining, err := strconv.Atoi(header.Get("X-RateLimit-Remaining"))
	spent := err == nil && remaining == 0
	named := strings.Contains(strings.ToLower(status.Message), "secondary rate limit")
	at, timed := retryAfter(header, now)

	if status.StatusCode == http.StatusForbidden && !timed && !spent && !named {
		return nil
	}

	if !timed && spent {
		if unix, err := strconv.ParseInt(header.Get("X-RateLimit-Reset"), 10, 64); err == nil {
			at, timed = time.Unix(unix, 0), true
		}
	}

	// A named time is on GitHub's clock. One before now, as on a host whose clock runs ahead, would
	// spend every attempt at once on the limit.
	if !timed || at.Before(now) {
		at = now.Add(unnamedWait << met)
	}

	status.rateLimited = true

	return &RateLimitError{
		RetryAt:   at.UTC(),
		Limit:     limit,
		Remaining: remaining,
		Secondary: named || !spent,
		Status:    status,
	}
}

// retryAfter returns the time the Retry-After of h names, in seconds from now or as an HTTP date, and
// false when h has none that parses.
func retryAfter(h http.Header, now time.Time) (time.Time, bool) {
	value := strings.TrimSpace(h.Get("Retry-After"))

	// ParseUint returns the largest value with ErrRange, which it reports only for a run of digits.
	secs, err := strconv.ParseUint(value, 10, 64)
	if err == nil || errors.Is(err, strconv.ErrRange) {
		return now.Add(time.Duration(min(secs, math.MaxInt64/uint64(time.Second))) * time.Second), true
	}

	at, err := http.ParseTime(value)

	return at, err == nil
}
