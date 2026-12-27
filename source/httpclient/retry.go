package httpclient

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.vipengele.org/commons/clock"
	"go.vipengele.org/resilience"
)

// defaultRetryAfterCeiling is the longest Retry-After a retry Filter waits when no ceiling is set.
const defaultRetryAfterCeiling = 30 * time.Second

// retryConfig holds the settings RetryOptions change.
type retryConfig struct {
	clock    clock.Clock
	ceiling  time.Duration
	classify func(RetryOutcome) (RetryDecision, bool)
}

// A RetryOption adjusts a retry Filter.
type RetryOption func(*retryConfig)

// WithRetryClock sets the clock a retry Filter measures a Retry-After date against. The default is
// clock.System(); a nil c keeps it. The waits between attempts are the policy's, on its own clock.
func WithRetryClock(c clock.Clock) RetryOption {
	return func(cfg *retryConfig) {
		if c != nil {
			cfg.clock = c
		}
	}
}

// WithRetryAfterCeiling sets the longest Retry-After a retry Filter waits. A response asking for a
// longer wait is not retried and is returned as it is. The ceiling holds for a RetryAfter decision
// of a classifier too (WithRetryClassifier). A d of 0 selects the default, 30 seconds,
// and a negative d sets no ceiling.
func WithRetryAfterCeiling(d time.Duration) RetryOption {
	return func(cfg *retryConfig) {
		if d == 0 {
			d = defaultRetryAfterCeiling
		}

		cfg.ceiling = d
	}
}

// A RetryOutcome is what one attempt of a request ended with, as a retry Filter shows it to the
// classifier of WithRetryClassifier. It is valid until the classifier returns.
type RetryOutcome struct {
	// Request is the request the Filter received. The classifier must not modify it or read its
	// body.
	Request *http.Request

	// Response is the response of the attempt, nil when Err is set. The classifier reads its body
	// through Body alone, and must not close it. The body of a 101 Switching Protocols response is
	// the upgraded connection, which the classifier leaves unread and decides on by the status and
	// the headers.
	Response *http.Response

	// Err is the error of the attempt, nil when Response is set. For an attempt the policy ended it is
	// the policy's error, such as the refusal of a timeout composed into it.
	Err error

	// Attempt is the number of the attempt, counted from 1.
	Attempt int
}

// Body returns the first limit bytes of the response body, or all of it when it is shorter. It
// reads them when called and joins them back in front of the rest, so whoever reads the body
// afterwards gets it whole, and a further call starts again at the first byte. When reading fails
// it returns the bytes read before the error and an error that quotes nothing the server sent; the
// body yields the original error after those bytes. It returns nothing when there is no response,
// the response has no body, or limit is 0 or less, and nothing for a 101 Switching Protocols
// response, whose upgraded connection it leaves unread: no context interrupts a read of one, so a
// silent peer would block it for good.
func (o RetryOutcome) Body(limit int64) ([]byte, error) {
	if o.Response == nil || o.Response.Body == nil || o.Response.StatusCode == http.StatusSwitchingProtocols {
		return nil, nil
	}

	head, body, err := peekBody(o.Response.Body, limit)
	o.Response.Body = body

	return head, redactBodyError(err)
}

// A RetryDecision says whether an attempt is followed by another, and after which wait. RetryAfter,
// RetryWithBackoff and DoNotRetry return one; the zero RetryDecision is DoNotRetry's.
type RetryDecision struct {
	retry   bool
	backoff bool
	wait    time.Duration
}

// RetryAfter returns the decision to send the request again after d. A d of 0 or less sends it at
// once.
func RetryAfter(d time.Duration) RetryDecision {
	return RetryDecision{retry: true, wait: max(d, 0)}
}

// RetryWithBackoff returns the decision to send the request again after the policy's own delay.
func RetryWithBackoff() RetryDecision {
	return RetryDecision{retry: true, backoff: true}
}

// DoNotRetry returns the decision to send the request no more, whatever the policy does with the
// attempt afterwards.
func DoNotRetry() RetryDecision {
	return RetryDecision{}
}

// WithRetryClassifier sets the function that decides whether an attempt is followed by another. The
// Filter asks classify about every response, one of status 200 included, and about every error of
// the Transport it wraps. The error of a send the policy ended, such as by a timeout composed into
// it, is the policy's. A decision returned with true replaces the Filter's rules on the status, on
// the method and on Retry-After for that attempt; false keeps them. The last WithRetryClassifier
// given is the one that applies, and a nil classify selects the Filter's own rules. Requests sent at
// once call classify concurrently.
//
// A decision to retry also overrides the rule that only an idempotent request is sent again: it is
// the caller's statement that the server did nothing with the request, so a POST the server may
// have carried out must not get one.
//
// A decision cannot cause a retry after a *resilience.RefusalError other than a timeout, a
// *resilience.ConfigError, a *ConfigError, a *RedirectHostError, a *RedirectSchemeError, a
// *RedirectBodyError or a *RedirectLimitError, once the request's context has ended, for a request
// whose body cannot be opened again or that declares trailers, or beyond the policy's attempts.
//
// The Filter does not wait for a RetryAfter longer than the ceiling (WithRetryAfterCeiling), or
// longer than the time left, on the system clock whatever the Filter's clock, until the deadline of
// the request's context: it returns the response or the error it has at once. The delay of a
// RetryWithBackoff is not compared with either.
//
// A policy retries only a failed attempt, so an answer decided to be retried is a failure to the
// policy whatever its status, and counts as one for a circuit breaker composed into it. DoNotRetry
// does not make a failed status a success: a 503 still counts as a failure. When the attempts run
// out on such an answer, the Filter returns the response with a nil error.
//
// classify runs within the attempt, so a timeout composed into the policy bounds what it reads with
// RetryOutcome.Body. When the policy ends the attempt before classify returns, the response is
// discarded and the attempt fails with the policy's error. A DoNotRetry holds even then; any other
// answer is dropped, and classify is asked again, about that error. When the request's context ends
// before classify returns, the attempt fails with an error matching that context's, unless the policy
// had ended the attempt before, and the request is not sent again.
//
// The decision is settled when the attempt ends. An error the policy puts in place of the attempt's
// afterwards, such as the refusal of a timeout that passes just then, is not shown to classify and
// does not change the decision.
func WithRetryClassifier(classify func(RetryOutcome) (RetryDecision, bool)) RetryOption {
	return func(cfg *retryConfig) {
		cfg.classify = classify
	}
}

// retryPolicy returns the retry policy that sends req.
type retryPolicy func(req *http.Request) (resilience.Policy, error)

// RetryFilter returns a Filter, placed at OrderRetry, that sends each request
// through one call of p's Do, each call of the operation sending one attempt. p is what
// resilience.NewRetry returned, or a policy a resilience.PolicySet holds for the retry kind. It
// returns a *ConfigError when p is nil, or when p is one of resilience's exported policies of
// another kind: a *resilience.Bulkhead, *resilience.CircuitBreaker or *resilience.RateLimiter, or a
// policy with a Deadline method, such as a timeout. resilience exports no retry type, so any other
// policy, including a resilience.Compose of several policies or a caller's wrapper around one, is
// not checked and is used as the retry policy; each request then runs through one call of its Do.
//
// The Filter is named "<name>/retry" for a p named <name>, or p's name when it already ends in
// "/retry", as a resilience.PolicySet names its policies, so a policy of another kind
// sharing p's name keeps its own Filter in the chain.
//
// The Filter replaces, for each request, the predicate and the delay hook of p (see
// resilience.WithRetryPredicate and resilience.WithRetryDelay); the attempts and the backoff stay
// p's. An attempt fails with an error from the Transport it wraps, or with a response of status
// 5xx, 408 or 429. A failed attempt is retried only when all of these hold:
//
//   - the method is GET, HEAD, OPTIONS, TRACE, PUT or DELETE, or the request carries an
//     Idempotency-Key header or the Idempotent attribute set to true;
//   - the request has no body, or a GetBody that opens it again;
//   - the request declares no trailers: its Trailer field is nil;
//   - the error is not a *resilience.RefusalError other than a timeout, a *resilience.ConfigError
//     or a *ConfigError;
//   - the error is not a redirect a RedirectPolicy refuses: a *RedirectHostError,
//     *RedirectSchemeError, *RedirectBodyError or *RedirectLimitError;
//   - the request's context has not ended;
//   - the response asks, with Retry-After, for no wait longer than the ceiling
//     (WithRetryAfterCeiling).
//
// WithRetryClassifier lets the caller decide for an attempt in place of the rules on the status, the
// method and Retry-After.
//
// The wait before a retry is the failed response's Retry-After, in seconds or as an HTTP date on
// the Filter's clock (WithRetryClock), a date in the past counting as no wait; without one it is
// p's backoff.
//
// Whether another attempt may follow, and its wait, is settled once, by what the attempt itself ended
// with, and holds for every policy inside p: an error a policy puts in its place afterwards, such as
// the refusal of a timeout that passes just then, does not change it, and a success so replaced is
// followed by another attempt when the rules on the request allow one. A retry policy composed inside
// p is bound by it too, though it waits its own backoff, not Retry-After or a classifier's wait: when
// it asks for an attempt that is not allowed, nothing is sent and the latest attempt's result stands.
//
// Each attempt is a clone of the request whose context records its number (Attempt), with a body
// from GetBody after the first. The send of an attempt is bounded by the context p passes to its
// operation as well as by the request's, so a timeout composed into p bounds each attempt it wraps,
// and an attempt it cuts short fails with its refusal, a response that arrives after that included;
// the response body, once returned, is bounded by the request's context alone.
//
// When the attempts run out, or a failed response is not retried, the Filter returns that response
// with a nil error, so the terminals report its status. Otherwise it returns the response of the
// attempt that succeeded, or the error and a nil response; it closes the body of every other
// response it received without reading the rest. It records the number of attempts it made under
// Attempts in the request's Attributes.
func RetryFilter(p resilience.Policy, opts ...RetryOption) (Filter, error) {
	p, err := asRetryPolicy(p)
	if err != nil {
		return nil, err
	}

	return newRetryFilter(filterName(p.Name(), "retry"), func(*http.Request) (resilience.Policy, error) { return p, nil }, opts), nil
}

// RetryFilterBy returns a Filter, named "retry" and placed at OrderRetry, that sends each request
// as RetryFilter does, through the retry policy set holds under namer's name for the request,
// resolved with resilience.Get when the request is sent. A request whose name is empty, or whose
// policy Get refuses, fails with Get's error and is not sent. It returns a *ConfigError when set or
// namer is nil.
func RetryFilterBy(set *resilience.PolicySet, namer func(*http.Request) string, opts ...RetryOption) (Filter, error) {
	if set == nil {
		return nil, &ConfigError{Field: "PolicySet", Reason: "is nil"}
	}

	if namer == nil {
		return nil, &ConfigError{Field: "Namer", Reason: "is nil"}
	}

	return newRetryFilter("retry", func(req *http.Request) (resilience.Policy, error) {
		p, err := resilience.Get[resilience.RetryConfig](set, namer(req))
		if err != nil {
			return nil, err
		}

		return asRetryPolicy(p)
	}, opts), nil
}

// asRetryPolicy returns p, and a *ConfigError when p is nil or of a kind other than retry.
// resilience exports no retry type, so the kinds it does export are refused by elimination and
// any other policy is taken as a retry policy.
func asRetryPolicy(p resilience.Policy) (resilience.Policy, error) {
	if p == nil {
		return nil, &ConfigError{Field: "Policy", Reason: "is nil"}
	}

	switch p.(type) {
	case *resilience.Bulkhead, *resilience.CircuitBreaker, *resilience.RateLimiter, resilience.Deadliner:
		return nil, &ConfigError{Field: "Policy", Reason: "is not a retry policy"}
	}

	return p, nil
}

// newRetryFilter returns the retry Filter called name, which sends each request through the
// policy that policy resolves for it.
func newRetryFilter(name string, policy retryPolicy, opts []RetryOption) Filter {
	cfg := retryConfig{clock: clock.System(), ceiling: defaultRetryAfterCeiling}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	return NewFilter(name, OrderRetry, func(next Transport) Transport {
		return TransportFunc(func(req *http.Request) (*http.Response, error) {
			p, err := policy(req)
			if err != nil {
				closeRequestBody(req)

				return nil, err
			}

			// A body declaring trailers sets their values on req's Trailer map at its end, while
			// net/http may still be sending it after the attempt returns, so the request is sent
			// once: a further attempt would clone the map as the first one writes it. The decision
			// reads req's own field: the context marker declaresTrailers prefers is written by the
			// Engine below this Filter, so one inherited from an outer request would misclassify req.
			trailers := req.Trailer != nil
			call := &retryCall{cfg: cfg, next: next, req: req, retryable: !trailers && retryableRequest(req), trailers: trailers}
			call.verdict.again = call.retryable

			return call.run(p)
		})
	})
}

// attemptStatusError is the error of an attempt that received a response of a failed status, or one
// the classifier decided to retry. It stays inside the Filter: the response itself is what the
// Filter returns.
type attemptStatusError struct {
	code int
}

func (e attemptStatusError) Error() string {
	return fmt.Sprintf("httpclient: attempt received status %d", e.code)
}

// attemptEnd is the cause an attempt's context ends with when the policy ended the attempt while the
// request's own context was live. It tells the Filters beneath that end from a caller's cancellation,
// and stays beneath the Filter, which returns cause.
type attemptEnd struct {
	cause error
}

func (e *attemptEnd) Error() string { return e.cause.Error() }

func (e *attemptEnd) Unwrap() error { return e.cause }

// retryVerdict says whether another attempt may follow the latest one, and after which wait.
type retryVerdict struct {
	again bool
	// wait is the wait before the next attempt when waits is set; it is the policy's backoff otherwise.
	wait  time.Duration
	waits bool
}

// retryCall is the state of one request through a retry Filter. The response of the latest
// attempt is held until the next attempt starts, the delay before it runs, or the call ends.
//
// The verdict is what lets a request be sent again. Each attempt settles it once, from what the
// attempt ended with, and attempt sends nothing against it, whichever policy asks. It is kept here
// and not in the attempt's error, which a policy can replace and a composed retry policy judges by
// its own predicate.
type retryCall struct {
	cfg       retryConfig
	next      Transport
	req       *http.Request
	retryable bool
	trailers  bool

	mu       sync.Mutex
	attempts int
	held     *http.Response
	done     bool
	// verdict is spent by the attempt it allows. While an attempt is being sent it holds the rules on
	// the request alone.
	verdict retryVerdict
	// lastErr is what the latest attempt returned, nil for a success, and errAttemptInFlight's error
	// while an attempt is being sent.
	lastErr error
}

// errAttemptInFlight is the result of a call whose attempt is still being sent: a further attempt
// refused meanwhile returns it, since a nil would report a success with no response held.
func errAttemptInFlight() error {
	return errors.New("httpclient: an attempt of the request is still being sent")
}

// run sends the request through p and returns the outcome.
func (c *retryCall) run(p resilience.Policy) (*http.Response, error) {
	ctx := resilience.WithRetryPredicate(c.req.Context(), c.retry)
	ctx = resilience.WithRetryDelay(ctx, c.delay)

	err := p.Do(ctx, c.attempt)

	c.mu.Lock()
	c.done = true
	resp, attempts := c.held, c.attempts
	c.held = nil
	c.mu.Unlock()

	setAttempts(AttributesFrom(c.req.Context()), attempts)

	if attempts == 0 {
		closeRequestBody(c.req)
	}

	var status attemptStatusError
	if err == nil || errors.As(err, &status) {
		return resp, nil
	}

	discard(resp)

	return nil, err
}

// attempt sends the next attempt and settles the verdict on it. A response of a failed status, or one
// the classifier decided to retry, is held and reported as an attemptStatusError; any other response
// is held as the result.
//
// An attempt that the verdict on the latest one refuses is not sent: it returns the latest result, a
// success included, whose response stays held. One that the verdict allows is not sent either once
// the request's context has ended, and fails with that context's error, since the delay before it has
// closed the response the latest result stands for.
func (c *retryCall) attempt(opCtx context.Context) error {
	ended := c.req.Context().Err()

	c.mu.Lock()

	switch again := c.attempts > 0; {
	case c.done:
		c.mu.Unlock()

		return context.Canceled
	case again && !c.verdict.again:
		defer c.mu.Unlock()

		return c.lastErr
	case again && ended != nil:
		c.mu.Unlock()

		return ended
	}

	c.verdict = retryVerdict{again: c.retryable}
	c.lastErr = errAttemptInFlight()
	c.attempts++
	n, prev := c.attempts, c.held
	c.held = nil
	c.mu.Unlock()

	discard(prev)

	resp, verdict, err := c.send(opCtx, n)

	c.mu.Lock()
	defer c.mu.Unlock()

	c.verdict, c.lastErr = verdict, err

	if resp == nil {
		return err
	}

	// The policy has returned without this attempt, so nothing will read or close its response.
	if c.done {
		discard(resp)

		return context.Canceled
	}

	c.held = resp

	return err
}

// send sends attempt n and returns its response, with an error when the attempt counts as failed, or
// a nil response and the error, and the verdict on it.
//
// The attempt is sent under a context derived from the request's, which hears the end of opCtx,
// the context the policy passes to the operation, only while the send is in flight and the
// classifier decides on its outcome: a policy composed with a timeout bounds both, and the
// response body outlives the policy's Do, which ends opCtx as it returns. The derived context is
// released when the response body is closed, or at once on an error or a response without a body.
func (c *retryCall) send(opCtx context.Context, n int) (*http.Response, retryVerdict, error) {
	ctx := c.req.Context()
	actx, cancel := context.WithCancelCause(ctx)
	stop := context.AfterFunc(opCtx, func() {
		cause := context.Cause(opCtx)

		// The end of the request's context can reach opCtx before actx.
		if ctx.Err() == nil {
			cause = &attemptEnd{cause: cause}
		}

		cancel(cause)
	})

	areq, err := attemptRequest(actx, c.req, n)
	if err != nil {
		stop()
		cancel(nil)

		return nil, c.judge(nil, err, RetryDecision{}, false), err
	}

	if c.trailers {
		// Clone copies Trailer, and the body sets the trailer values at its end on req's map, so
		// the attempt shares that map for them to be sent. Without GetBody nothing beneath the
		// Filter, such as net/http resending on a new HTTP/2 connection, opens the body again.
		areq.Trailer = c.req.Trailer
		areq.GetBody = nil
	}

	resp, err := c.next.RoundTrip(areq)

	// The send ended because opCtx did: its cause, a timeout's refusal, is the attempt's error. That
	// holds when the request's context has ended since, as err can carry the attemptEnd.
	end, policyEnded := context.Cause(actx).(*attemptEnd)
	policyEnded = policyEnded && err != nil

	switch {
	case policyEnded:
		resp, err = nil, end.cause
	case err != nil:
		resp, err = nil, withContextError(ctx, err)
	case resp == nil:
		err = errNilResponse()
	case failedStatus(resp.StatusCode):
		err = attemptStatusError{code: resp.StatusCode}
	}

	if resp == nil || resp.Body == nil {
		cancel(nil)
	} else {
		resp.Body = onClose(resp.Body, func() { cancel(nil) })
	}

	decision, decided := c.classify(resp, err, n)
	opEnded, ended, asked := !stop(), ctx.Err(), c.cfg.classify != nil

	switch {
	case policyEnded:
		// err is the end of opCtx already, and the classifier was asked about it.
	// The request's context reaches opCtx in no set order, so its own end is checked first: a composed
	// policy tells its error apart from a failure.
	case asked && ended != nil:
		discard(resp)

		resp = nil

		if !errors.Is(err, ended) {
			err = ended
		}
	// The end of opCtx cuts off the response body and takes the place of what the classifier was asked
	// about, so only its DoNotRetry stands. An error no classifier was asked about stands too.
	case opEnded && (asked || resp != nil):
		discard(resp)

		resp, err = nil, withContextError(ctx, context.Cause(opCtx))

		if !decided || decision.retry {
			decision, decided = c.classify(nil, err, n)
		}
	}

	// A policy retries only a failed attempt.
	if err == nil && decided && decision.retry {
		err = attemptStatusError{code: resp.StatusCode}
	}

	return resp, c.judge(resp, err, decision, decided), err
}

// classify returns the classifier's decision on attempt n, which ended with resp or with err, and
// false when there is none. It is called without the mutex, since the classifier is the caller's code
// and may block.
func (c *retryCall) classify(resp *http.Response, err error, n int) (RetryDecision, bool) {
	if c.cfg.classify == nil {
		return RetryDecision{}, false
	}

	outcome := RetryOutcome{Request: c.req, Response: resp, Attempt: n}
	if resp == nil {
		outcome.Err = err
	}

	return c.cfg.classify(outcome)
}

// judge returns the verdict on an attempt that ended with resp or with err, by the classifier's
// decision when decided is set and by the Filter's rules otherwise.
func (c *retryCall) judge(resp *http.Response, err error, decision RetryDecision, decided bool) retryVerdict {
	switch {
	case neverRetried(err):
		return retryVerdict{}
	case decided:
		return retryVerdict{
			again: !c.trailers && replayable(c.req) && c.follows(decision),
			wait:  decision.wait,
			waits: !decision.backoff,
		}
	case !c.retryable:
		return retryVerdict{}
	case resp == nil || !failedStatus(resp.StatusCode):
		return retryVerdict{again: true}
	}

	d, ok := retryAfter(resp.Header, c.cfg.clock.Now())
	if ok && c.cfg.ceiling >= 0 && d > c.cfg.ceiling {
		return retryVerdict{}
	}

	return retryVerdict{again: true, wait: d, waits: ok}
}

// neverRetried reports whether err is one no rule or decision retries: a refusal other than a
// timeout, a configuration error or a refused redirect.
func neverRetried(err error) bool {
	var (
		refusal   *resilience.RefusalError
		policyCfg *resilience.ConfigError
		clientCfg *ConfigError
		host      *RedirectHostError
		scheme    *RedirectSchemeError
		body      *RedirectBodyError
		limit     *RedirectLimitError
	)

	return errors.As(err, &refusal) && refusal.Reason != resilience.ReasonTimeout ||
		errors.As(err, &policyCfg) || errors.As(err, &clientCfg) ||
		errors.As(err, &host) || errors.As(err, &scheme) || errors.As(err, &body) || errors.As(err, &limit)
}

// retry is the predicate of the call: it reports the verdict on the latest attempt. The error of a
// matters only when a policy failed without making an attempt. It closes nothing: the policy may
// return as soon as it answers.
func (c *retryCall) retry(a resilience.Attempt) bool {
	if neverRetried(a.Err) || c.req.Context().Err() != nil {
		return false
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	return c.verdict.again
}

// follows reports whether the Filter carries out d: it is a retry, and a wait it names is within the
// ceiling and the time left to the deadline of the request's context, which is a time of the system
// clock.
func (c *retryCall) follows(d RetryDecision) bool {
	if !d.retry || d.backoff {
		return d.retry
	}

	if c.cfg.ceiling >= 0 && d.wait > c.cfg.ceiling {
		return false
	}

	deadline, ok := c.req.Context().Deadline()

	return !ok || d.wait <= time.Until(deadline)
}

// delay is the delay hook of the call. It runs only for an attempt that is retried, so it closes
// the held response, and returns the wait of the verdict. The wait is spent once: a policy that fails
// before the next attempt is sent is followed by its own backoff.
func (c *retryCall) delay(resilience.Attempt) (time.Duration, bool) {
	c.mu.Lock()
	resp, wait, waits := c.held, c.verdict.wait, c.verdict.waits
	c.held = nil
	c.verdict.wait, c.verdict.waits = 0, false
	c.mu.Unlock()

	discard(resp)

	return wait, waits
}

// retryableRequest reports whether req may be sent again: its method is idempotent or the caller
// marked it so, and its body is absent or can be opened again.
func retryableRequest(req *http.Request) bool {
	if !replayable(req) {
		return false
	}

	switch req.Method {
	case "", http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace, http.MethodPut, http.MethodDelete:
		return true
	}

	return hasIdempotencyKey(req.Header) || idempotent(AttributesFrom(req.Context()))
}

// replayable reports whether the body of req is absent or can be opened again.
func replayable(req *http.Request) bool {
	return req.Body == nil || req.Body == http.NoBody || req.GetBody != nil
}

// hasIdempotencyKey reports whether h carries a non-empty Idempotency-Key under any key that
// canonicalizes to it: a caller assigning to the map directly may use a key in another case.
func hasIdempotencyKey(h http.Header) bool {
	for key, values := range h {
		if len(values) > 0 && values[0] != "" && http.CanonicalHeaderKey(key) == "Idempotency-Key" {
			return true
		}
	}

	return false
}

// retryAfter returns the wait the Retry-After header of h asks for, measured from now, and false
// when h has none or it is neither a number of seconds nor an HTTP date. A date in the past is no
// wait; a number of seconds too large for a time.Duration, or for a uint64, is the longest one.
func retryAfter(h http.Header, now time.Time) (time.Duration, bool) {
	v := strings.TrimSpace(h.Get("Retry-After"))
	if v == "" {
		return 0, false
	}

	secs, err := strconv.ParseUint(v, 10, 64)
	if err == nil {
		if secs > uint64(math.MaxInt64/int64(time.Second)) {
			return math.MaxInt64, true
		}

		return time.Duration(secs) * time.Second, true
	}

	// ParseUint reports ErrRange only for a run of digits, too many seconds for a uint64.
	if errors.Is(err, strconv.ErrRange) {
		return math.MaxInt64, true
	}

	at, err := http.ParseTime(v)
	if err != nil {
		return 0, false
	}

	return max(at.Sub(now), 0), true
}
