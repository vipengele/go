package httpclient

import (
	"io"
	"net/http"
	"sync"

	"go.vipengele.org/resilience"
)

// drainLimit bounds how much of a discarded response body is read before it is closed, so a
// connection with a short remainder is reused and one with a long remainder is not held up.
const drainLimit = 4 << 10

// failedStatus reports whether a response status marks a failed attempt: any 5xx, 408 Request
// Timeout and 429 Too Many Requests.
func failedStatus(code int) bool {
	return code >= http.StatusInternalServerError && code < 600 ||
		code == http.StatusRequestTimeout ||
		code == http.StatusTooManyRequests
}

func attemptsKey() Key[int] {
	return NewKey[int]("httpclient.attempts")
}

func circuitStateKey() Key[resilience.State] {
	return NewKey[resilience.State]("httpclient.circuit-state")
}

// Idempotent returns the key of the attribute that marks a request safe to send again whatever
// its method. A caller sets it with Request.Attr; a retrying Filter reads it.
func Idempotent() Key[bool] {
	return NewKey[bool]("httpclient.idempotent")
}

// Attempts returns the number of attempts a retrying Filter made for the request a, and false
// when it recorded none or a is nil.
func Attempts(a *Attributes) (int, bool) {
	return attemptsKey().Get(a)
}

// CircuitState returns the state of the circuit a circuit-breaking Filter consulted for the
// request a, and false when it recorded none or a is nil.
func CircuitState(a *Attributes) (resilience.State, bool) {
	return circuitStateKey().Get(a)
}

// setAttempts records n under Attempts. A nil a records nothing.
func setAttempts(a *Attributes, n int) {
	if a != nil {
		attemptsKey().Set(a, n)
	}
}

// setCircuitState records s under CircuitState. A nil a records nothing.
func setCircuitState(a *Attributes, s resilience.State) {
	if a != nil {
		circuitStateKey().Set(a, s)
	}
}

// idempotent reports whether the caller marked the request of a idempotent.
func idempotent(a *Attributes) bool {
	v, _ := Idempotent().Get(a)

	return v
}

// closeNotifier is a response body that runs fn once, after the first Close.
type closeNotifier struct {
	io.ReadCloser

	once sync.Once
	fn   func()
}

// onClose returns body wrapped so that fn runs once, after body is closed. A second Close closes
// the body again, returns its error and does not run fn.
func onClose(body io.ReadCloser, fn func()) io.ReadCloser {
	return &closeNotifier{ReadCloser: body, fn: fn}
}

func (c *closeNotifier) Close() error {
	err := c.ReadCloser.Close()

	c.once.Do(c.fn)

	return err
}

// attemptRequest returns a clone of req for attempt n, counted from 1, whose context records the
// attempt. The first attempt keeps req's body; a later one gets a fresh body from GetBody, which
// is an error when GetBody fails. req is left unchanged.
func attemptRequest(req *http.Request, n int) (*http.Request, error) {
	clone := req.Clone(WithAttempt(req.Context(), n))

	if n > 1 && req.GetBody != nil {
		body, err := req.GetBody()
		if err != nil {
			return nil, err
		}

		clone.Body = body
	}

	return clone, nil
}

// discard reads a bounded part of resp's body and closes it, so the connection can be reused. It
// does nothing for a nil resp or one without a body.
func discard(resp *http.Response) {
	if resp == nil || resp.Body == nil {
		return
	}

	_, _ = io.CopyN(io.Discard, resp.Body, drainLimit)
	_ = resp.Body.Close()
}
