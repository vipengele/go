package httpclient

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"sync"
	"time"

	"go.vipengele.org/commons/logging"
	"go.vipengele.org/resilience"
)

const (
	callMessage    = "http request"
	notSentMessage = "http request not sent"

	requestIDHeader = "X-Request-Id"
)

// loggedCallKey is the context key of the *loggedCall of the call a request belongs to. A Client
// used as another's Engine or inside its chain sets its own, so each Client counts its own sends.
type loggedCallKey struct{}

// A loggedCall is what the probe saw of one call. An attempt a policy abandoned can still be
// running when the record is written, so its fields are guarded by mu.
type loggedCall struct {
	mu    sync.Mutex
	sends int
	// last is the send that started last, nil before the first.
	last *loggedSend
}

// A loggedSend is one request handed to the Engine. The status is 0 until a response arrives.
type loggedSend struct {
	status    int
	requestID string
}

// logCalls returns the Transport that sends each request through next, a chain that ends in a
// probe, and writes one record of the call to logger once next returns. It sits outside every
// Filter, so the record holds the outcome the caller gets, after retries, refusals and the replay
// of an auth Filter.
func logCalls(logger *logging.Logger, next Transport) Transport {
	return TransportFunc(func(req *http.Request) (*http.Response, error) {
		ctx := req.Context()
		call := &loggedCall{}
		start := time.Now()

		resp, err := next.RoundTrip(req.WithContext(context.WithValue(ctx, loggedCallKey{}, call)))
		if err == nil && resp == nil {
			err = errNilResponse()
		}

		call.write(logger, req, resp, err, time.Since(start))

		return resp, err
	})
}

// probeSends returns the Transport that records each request handed to engine in the loggedCall of
// its context. It sits inside every Filter, so it sees each attempt as it goes on the wire. A
// redirect the Engine follows is part of the send it answers.
func probeSends(engine Transport) Transport {
	return TransportFunc(func(req *http.Request) (*http.Response, error) {
		ctx := req.Context()

		// A Filter that replaces the request's context leaves the send without a call to count in.
		call, ok := ctx.Value(loggedCallKey{}).(*loggedCall)
		if !ok {
			return engine.RoundTrip(req)
		}

		ended := ctx.Err() != nil
		send := call.begin()

		resp, err := engine.RoundTrip(req)

		var refused *ConfigError
		call.end(send, resp, err != nil && (ended || errors.As(err, &refused)))

		return resp, err
	})
}

// begin counts a send and makes it the last.
func (c *loggedCall) begin() *loggedSend {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.sends++
	c.last = &loggedSend{}

	return c.last
}

// end records the response of send. An unsent one, which the Engine refused or whose context had
// ended before it reached the Engine, is not counted.
func (c *loggedCall) end(send *loggedSend, resp *http.Response, unsent bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if unsent {
		c.sends--
	}

	if resp != nil {
		send.status, send.requestID = resp.StatusCode, resp.Header.Get(requestIDHeader)
	}
}

// write writes the record of the call that sent req and returned resp or err. It uses req's own
// context, so the record carries the execution context of the caller.
func (c *loggedCall) write(logger *logging.Logger, req *http.Request, resp *http.Response, err error, elapsed time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	var outcome loggedSend

	switch {
	case err == nil:
		outcome = loggedSend{status: resp.StatusCode, requestID: resp.Header.Get(requestIDHeader)}
	case c.last != nil && c.last.status >= http.StatusInternalServerError && refusedByPolicy(err):
		// The refusal hides the 5xx that led to it, so the record carries that response's status.
		outcome = *c.last
	}

	message := callMessage
	if c.sends == 0 {
		message = notSentMessage
	}

	fields := []slog.Attr{slog.String("method", cmp.Or(req.Method, http.MethodGet))}
	if req.URL != nil {
		// URL.Host holds no userinfo.
		fields = append(fields, slog.String("host", req.URL.Host), slog.String("path", req.URL.EscapedPath()))
	}

	if outcome.status != 0 {
		fields = append(fields, slog.Int("status", outcome.status))
	}

	fields = append(fields, slog.Duration("elapsed", elapsed), slog.Int("sends", c.sends))

	attrs := []slog.Attr{slog.GroupAttrs("http", fields...)}
	if outcome.requestID != "" {
		attrs = append(attrs, slog.String("downstream_request_id", outcome.requestID))
	}

	if err != nil {
		attrs = append(attrs, slog.Any("err", loggedError(err)))
	}

	ctx := req.Context()
	logger.LogAttrs(ctx, callLevel(ctx, outcome.status, err), message, attrs...)
}

// callLevel returns the level of the record of a call that ended in err, or in a response when err
// is nil. status is the one the record carries, 0 for none. The error of a cancelled call is
// Info, unless it reports a failure the cancellation did not cause.
func callLevel(ctx context.Context, status int, err error) slog.Level {
	var (
		clientCfg    *ConfigError
		policyCfg    *resilience.ConfigError
		tokenRefused *TokenRefusedError
		tokenFailed  *TokenEndpointError
	)

	switch {
	case status >= http.StatusInternalServerError,
		errors.As(err, &clientCfg),
		errors.As(err, &policyCfg),
		errors.As(err, &tokenRefused),
		errors.As(err, &tokenFailed) && tokenFailed.StatusCode >= http.StatusInternalServerError:
		return slog.LevelError
	case err == nil, errors.Is(ctx.Err(), context.Canceled):
		return slog.LevelInfo
	default:
		return slog.LevelWarn
	}
}

// refusedByPolicy reports whether err is the refusal of a policy that did not let a request
// through. A timeout is not one: it ends a request already let through.
func refusedByPolicy(err error) bool {
	var refusal *resilience.RefusalError

	return errors.As(err, &refusal) && refusal.Reason != resilience.ReasonTimeout
}

// loggedError returns err as a record carries it. An http.Client used as an Engine without
// NewClientEngine names the whole URL in its *url.Error, query included, so a *url.Error is
// written with its URL cut as the Engine cuts it, on a copy that leaves the caller's error as it
// is. The text of an error wrapped around it can quote the URL too and is left out.
func loggedError(err error) error {
	var urlErr *url.Error
	if !errors.As(err, &urlErr) {
		return err
	}

	redacted := *urlErr

	return redactURLError(&redacted)
}
