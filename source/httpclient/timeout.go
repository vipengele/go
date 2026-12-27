package httpclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"

	"go.vipengele.org/resilience"
)

// deadlinePolicy returns the timeout policy that bounds req.
type deadlinePolicy func(req *http.Request) (resilience.Deadliner, error)

// TimeoutFilter returns a Filter, placed at OrderTimeout, that bounds each
// request, and the reading of its response body, by p's deadline. p is what resilience.NewTimeout
// returned, or a policy a resilience.PolicySet holds for the timeout kind; it returns a
// *ConfigError when p is nil or is not a resilience.Deadliner.
//
// The Filter is named "<name>/timeout" for a p named <name>, or p's name when it already ends in
// "/timeout", as a resilience.PolicySet names its policies, so a policy of another kind
// sharing p's name keeps its own Filter in the chain.
//
// The Filter holds the deadline with p's Deadline rather than Do, since Do ends the context as soon
// as the call returns, which would cut off every response body. It sends a clone of the request
// under the context Deadline derives, and keeps the deadline until the response body is closed,
// which ends it; a body read that fails because the deadline passed returns an error matching the
// *resilience.RefusalError for resilience.ReasonTimeout. A send that fails after the deadline passed
// returns that refusal and a nil response; one that fails for any other reason, the end of the
// caller's own context included, returns its error unchanged. Behind a retry Filter the deadline
// bounds each attempt; without one it bounds the request.
//
// The body of a 101 Switching Protocols response, the upgraded connection, is closed at the
// deadline, or when the caller's context ends first. A blocked read then fails as above, and a write
// with the connection's own error.
func TimeoutFilter(p resilience.Policy) (Filter, error) {
	d, err := asDeadliner(p)
	if err != nil {
		return nil, err
	}

	return newTimeoutFilter(filterName(p.Name(), "timeout"), func(*http.Request) (resilience.Deadliner, error) { return d, nil }), nil
}

// TimeoutFilterBy returns a Filter, named "timeout" and placed at OrderTimeout, that bounds each
// request as TimeoutFilter does, by the timeout policy set holds under namer's name for the
// request, resolved with resilience.Get when the request is sent. A request whose name is empty,
// or whose policy Get refuses, fails with Get's error and is not sent. It returns a *ConfigError
// when set or namer is nil.
func TimeoutFilterBy(set *resilience.PolicySet, namer func(*http.Request) string) (Filter, error) {
	if set == nil {
		return nil, &ConfigError{Field: "PolicySet", Reason: "is nil"}
	}

	if namer == nil {
		return nil, &ConfigError{Field: "Namer", Reason: "is nil"}
	}

	return newTimeoutFilter("timeout", func(req *http.Request) (resilience.Deadliner, error) {
		p, err := resilience.Get[resilience.TimeoutConfig](set, namer(req))
		if err != nil {
			return nil, err
		}

		return asDeadliner(p)
	}), nil
}

// asDeadliner returns p as a Deadliner, and a *ConfigError when p is nil or is not one.
func asDeadliner(p resilience.Policy) (resilience.Deadliner, error) {
	if p == nil {
		return nil, &ConfigError{Field: "Policy", Reason: "is nil"}
	}

	d, ok := p.(resilience.Deadliner)
	if !ok {
		return nil, &ConfigError{Field: "Policy", Reason: "is not a resilience.Deadliner"}
	}

	return d, nil
}

// newTimeoutFilter returns the timeout Filter called name, which bounds each request by the
// policy that policy resolves for it.
func newTimeoutFilter(name string, policy deadlinePolicy) Filter {
	return NewFilter(name, OrderTimeout, func(next Transport) Transport {
		return TransportFunc(func(req *http.Request) (*http.Response, error) {
			d, err := policy(req)
			if err != nil {
				closeRequestBody(req)

				return nil, err
			}

			opCtx, done := d.Deadline(req.Context())

			out := req.Clone(opCtx)
			// Clone copies Trailer, and the body sets the trailer values at its end on req's map, so
			// the clone shares that map.
			out.Trailer = req.Trailer

			resp, err := next.RoundTrip(out)
			if err != nil {
				// done tells the deadline from any other end of opCtx by its cause, so the end of
				// the caller's own context is never reported as a refusal.
				if refusal := done(err); refusal != nil {
					return nil, refusal
				}

				return nil, err
			}

			if resp == nil || resp.Body == nil {
				_ = done(nil)

				return resp, nil
			}

			// net/http stops watching opCtx once it hands the upgraded connection over, so without the
			// close a read on a silent peer blocks past the deadline.
			upgraded := resp.StatusCode == http.StatusSwitchingProtocols
			if upgraded {
				resp.Body = closeWhenDone(opCtx, resp.Body)
			}

			body := &deadlineBody{ReadCloser: resp.Body, ctx: req.Context(), opCtx: opCtx, upgraded: upgraded}
			resp.Body = withWriteSide(onClose(body, func() { _ = done(nil) }), resp.Body)

			return resp, nil
		})
	})
}

// A deadlineBody is a response body read under a timeout policy's deadline. ctx is the caller's
// context and opCtx the one the deadline derived from it. upgraded says that the body is the
// connection of a 101 Switching Protocols response, which the deadline closes.
type deadlineBody struct {
	io.ReadCloser

	ctx   context.Context
	opCtx context.Context

	upgraded bool
}

// Read reads from the body. A read that fails once the deadline has passed, while ctx is still
// live, returns the timeout refusal in place of the error. io.EOF, which reports a complete body,
// is kept, except on an upgraded connection: over TLS the peer can answer the close_notify of the
// deadline's close, which ends the read with io.EOF.
func (b *deadlineBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && (b.upgraded || !errors.Is(err, io.EOF)) {
		err = b.timeoutError(err)
	}

	return n, err
}

// timeoutError returns the refusal that is opCtx's cause when the deadline ended opCtx, and err
// otherwise. A ctx that has ended ends opCtx with its own cause, which is never this deadline's
// refusal even when it is a refusal of an outer timeout, so ctx is tested first. An err that only
// reports the end of opCtx, or is io.EOF, is replaced by the refusal; any other is kept beside it.
func (b *deadlineBody) timeoutError(err error) error {
	if b.ctx.Err() != nil {
		return err
	}

	var refusal *resilience.RefusalError
	if !errors.As(context.Cause(b.opCtx), &refusal) || refusal.Reason != resilience.ReasonTimeout {
		return err
	}

	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, io.EOF) {
		return refusal
	}

	return fmt.Errorf("%w: %w", refusal, err)
}
