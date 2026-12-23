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
	cfg LogConfig

	mu    sync.Mutex
	sends int
	// last is the send that started last, nil before the first.
	last *loggedSend
}

// A loggedSend is one request handed to the Engine.
type loggedSend struct {
	// headers holds the attribute of the request headers when they are logged.
	headers []slog.Attr
	// body is nil when the request body is not logged or there is none.
	body     *loggedBody
	response loggedResponse
	// prev is the send before this one, kept until this one has ended.
	prev *loggedSend
}

// A loggedResponse is what a record carries of a response beside its body. The status is 0 when no
// response arrived.
type loggedResponse struct {
	status    int
	requestID string
	// headers holds the attribute of the response headers when they are logged.
	headers []slog.Attr
}

// loggedResponse returns what a record carries of resp.
func (cfg LogConfig) loggedResponse(resp *http.Response) loggedResponse {
	r := loggedResponse{status: resp.StatusCode, requestID: resp.Header.Get(requestIDHeader)}
	if cfg.ResponseHeaders {
		r.headers = []slog.Attr{logging.Headers("http.response.headers", resp.Header)}
	}

	return r
}

// logCalls returns the Transport that sends each request through next, a chain that ends in a
// probe, and writes one record of the call to logger once next returns. It sits outside every
// Filter, so the record holds the outcome the caller gets, after retries, refusals and the replay
// of an auth Filter.
//
// When cfg logs response bodies the record waits for the caller to close the body, and holds what
// the caller read of it. A 101 Switching Protocols response is recorded at once and its body left as
// it is: the body is the upgraded connection, which has no end to wait for.
func logCalls(logger *logging.Logger, cfg LogConfig, next Transport) Transport {
	return TransportFunc(func(req *http.Request) (*http.Response, error) {
		ctx := req.Context()
		call := &loggedCall{cfg: cfg}
		start := time.Now()

		resp, err := next.RoundTrip(req.WithContext(context.WithValue(ctx, loggedCallKey{}, call)))
		if err == nil && resp == nil {
			err = errNilResponse()
		}

		elapsed := time.Since(start)
		outcome := call.outcome(resp, err)

		if !cfg.ResponseBody || err != nil || resp.StatusCode == http.StatusSwitchingProtocols || !hasBody(resp.Body) {
			call.write(logger, req, outcome, nil, err, elapsed)

			return resp, err
		}

		body := newLoggedBody(resp.Header, resp.ContentLength, cfg.MaxBodyBytes)
		resp.Body = withWriteSide(onClose(body.copy(resp.Body), func() {
			call.write(logger, req, outcome, body, nil, elapsed)
		}), resp.Body)

		return resp, nil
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
		send := &loggedSend{}

		if call.cfg.RequestHeaders {
			send.headers = []slog.Attr{logging.Headers("http.request.headers", req.Header)}
		}

		if call.cfg.RequestBody && hasBody(req.Body) {
			req, send.body = logRequestBody(req, call.cfg.MaxBodyBytes)
		}

		call.begin(send)

		resp, err := engine.RoundTrip(req)

		var refused *ConfigError
		call.end(send, resp, err != nil && (ended || errors.As(err, &refused)))

		return resp, err
	})
}

// begin counts send and makes it the last.
func (c *loggedCall) begin(send *loggedSend) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.sends++
	send.prev, c.last = c.last, send
}

// end records the response of send. An unsent one, which the Engine refused or whose context had
// ended before it reached the Engine, is not counted, and the send before it is the last again.
func (c *loggedCall) end(send *loggedSend, resp *http.Response, unsent bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if unsent {
		c.sends--

		if c.last == send {
			c.last = send.prev
		}
	}

	send.prev = nil

	if resp != nil {
		send.response = c.cfg.loggedResponse(resp)
	}
}

// outcome returns the response the record of a call that returned resp or err carries.
func (c *loggedCall) outcome(resp *http.Response, err error) loggedResponse {
	c.mu.Lock()
	defer c.mu.Unlock()

	switch {
	case err == nil:
		return c.cfg.loggedResponse(resp)
	case c.last != nil && c.last.response.status >= http.StatusInternalServerError && refusedByPolicy(err):
		// The refusal hides the 5xx that led to it, so the record carries that response's status.
		return c.last.response
	default:
		return loggedResponse{}
	}
}

// write writes the record of the call that sent req and ended in outcome or err. body is the copy
// of the response body, nil for none. It uses req's own context, so the record carries the
// execution context of the caller.
func (c *loggedCall) write(logger *logging.Logger, req *http.Request, outcome loggedResponse, body *loggedBody, err error, elapsed time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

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

	// The headers and bodies stand beside the group, under their whole names: a Logger with no rules
	// renders logging.Headers and logging.Content only outside a group.
	if c.last != nil {
		attrs = append(attrs, c.last.headers...)
		attrs = append(attrs, c.last.body.attrs("http.request.body")...)
	}

	attrs = append(attrs, outcome.headers...)
	attrs = append(attrs, body.attrs("http.response.body")...)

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
