package httpclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"go.vipengele.org/resilience"
)

// failedStatus reports whether a response status marks a failed attempt: any 5xx, 408 Request
// Timeout and 429 Too Many Requests.
func failedStatus(code int) bool {
	return code >= http.StatusInternalServerError && code < 600 ||
		code == http.StatusRequestTimeout ||
		code == http.StatusTooManyRequests
}

// filterName returns the name of the Filter a direct constructor makes for a policy named
// policyName of kind kind: "<policyName>/<kind>", so that policies of different kinds sharing a
// name each keep their Filter in a chain. A policyName already ending in "/<kind>", as a
// resilience.PolicySet names its policies, is returned unchanged.
func filterName(policyName, kind string) string {
	if strings.HasSuffix(policyName, "/"+kind) {
		return policyName
	}

	return policyName + "/" + kind
}

// errNilResponse is the error of a Transport that returned neither a response nor an error, which
// the Transport contract forbids and a Filter must not dereference.
func errNilResponse() error {
	return errors.New("httpclient: transport returned a nil response and a nil error")
}

// endedByCaller reports whether err, the error of a send under ctx, reports the cause the caller
// ended ctx with. It is false for every err once a retry Filter's policy ended ctx, so that a breaker
// judges err by itself. Only the cause of ctx tells the two apart: err can carry the refusal of
// another request.
func endedByCaller(ctx context.Context, err error) bool {
	if ctx.Err() == nil || !errors.Is(err, context.Cause(ctx)) {
		return false
	}

	_, ended := context.Cause(ctx).(*attemptEnd)

	return !ended
}

// withContextError returns err, the error of a send under ctx, wrapped so that it also matches
// ctx.Err() when the caller ended ctx with the cause err reports (endedByCaller): net/http fails such
// a send with the cause alone, and a circuit breaker leaves a caller's cancellation uncounted only by
// ctx.Err(). Any other err is returned unchanged, and so is one that already matches ctx.Err(), such
// as an Engine's error whose cause redactSendError replaced.
func withContextError(ctx context.Context, err error) error {
	if errors.Is(err, ctx.Err()) || !endedByCaller(ctx, err) {
		return err
	}

	return fmt.Errorf("%w: %w", ctx.Err(), err)
}

func attemptsKey() Key[int] {
	return NewKey[int]("httpclient.attempts")
}

func baseURLKey() Key[*url.URL] {
	return NewKey[*url.URL]("httpclient.base-url")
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

// BaseURL returns the base URL of the Client that sent the request a, and false when the Client
// has none or a is nil, also when a was used before by a Client that has one. The URL is a copy;
// changing it leaves the Client's unchanged. The value is informational, not a per-request
// guarantee: an Attr of the same name overrides it, and Attributes shared across Clients sending at
// once can hold another Client's base URL.
func BaseURL(a *Attributes) (*url.URL, bool) {
	u, ok := baseURLKey().Get(a)

	return u, ok && u != nil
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
// the body again, returns its error and does not run fn. The result keeps the Write and CloseWrite
// methods body implements.
func onClose(body io.ReadCloser, fn func()) io.ReadCloser {
	return withWriteSide(&closeNotifier{ReadCloser: body, fn: fn}, body)
}

// A writableBody is a body wrapper extended with the Write method of the body it wraps.
type writableBody struct {
	io.ReadCloser

	writer io.Writer
}

// Write writes to the wrapped body.
func (w *writableBody) Write(p []byte) (int, error) {
	return w.writer.Write(p)
}

// A halfCloseWritableBody is a writableBody extended with the CloseWrite method of the body it
// wraps.
type halfCloseWritableBody struct {
	*writableBody

	closeWriter closeWriter
}

// CloseWrite shuts down the write side of the wrapped body.
func (h *halfCloseWritableBody) CloseWrite() error {
	return h.closeWriter.CloseWrite()
}

// withWriteSide returns wrapper, which reads and closes body, extended with the Write and
// CloseWrite methods body implements, so that the io.ReadWriteCloser of a 101 Switching Protocols
// response stays one behind a Filter.
func withWriteSide(wrapper, body io.ReadCloser) io.ReadCloser {
	w, ok := body.(io.Writer)
	if !ok {
		return wrapper
	}

	rw := &writableBody{ReadCloser: wrapper, writer: w}

	if cw, ok := body.(closeWriter); ok {
		return &halfCloseWritableBody{writableBody: rw, closeWriter: cw}
	}

	return rw
}

func (c *closeNotifier) Close() error {
	err := c.ReadCloser.Close()

	c.once.Do(c.fn)

	return err
}

// An errorReader is a reader whose every Read fails with err.
type errorReader struct {
	err error
}

func (r errorReader) Read([]byte) (int, error) { return 0, r.err }

// peekBody reads up to limit bytes of body and returns them with a body that yields them again in
// front of the rest. When reading fails it returns the bytes read before the error, and the body
// yields the same error after them. The returned body closes body and keeps the Write and
// CloseWrite methods it implements. A limit of 0 or less reads nothing.
func peekBody(body io.ReadCloser, limit int64) ([]byte, io.ReadCloser, error) {
	head, err := io.ReadAll(io.LimitReader(body, limit))

	var rest io.Reader = body
	if err != nil {
		rest = errorReader{err: err}
	}

	// The body holds its own copy of the bytes, so a caller changing head leaves it whole.
	joined := struct {
		io.Reader
		io.Closer
	}{io.MultiReader(strings.NewReader(string(head)), rest), body}

	return head, withWriteSide(joined, body), err
}

// attemptRequest returns a clone of req for attempt n, counted from 1, under ctx extended with the
// attempt. The first attempt keeps req's body; a later one gets a fresh body from GetBody, which
// is an error when GetBody fails. req is left unchanged.
func attemptRequest(ctx context.Context, req *http.Request, n int) (*http.Request, error) {
	clone := req.Clone(WithAttempt(ctx, n))

	if n > 1 && req.GetBody != nil {
		body, err := req.GetBody()
		if err != nil {
			return nil, err
		}

		clone.Body = body
	}

	return clone, nil
}

// discard closes resp's body without reading it, since a read blocks on a peer that stalls and may
// have no deadline to end it. It does nothing for a nil resp or one without a body. To reuse an
// HTTP/1 connection, net/http reads a short remainder itself after the close, in the background and
// for a bounded time.
func discard(resp *http.Response) {
	if resp == nil || resp.Body == nil {
		return
	}

	_ = resp.Body.Close()
}
