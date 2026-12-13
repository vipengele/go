package httpclienttest

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"testing"
)

// A Step is one scripted outcome of a Transport call: a response or an error.
type Step struct {
	status int
	header http.Header
	body   string
	err    error
}

// A StepOption adjusts a Step made by Respond.
type StepOption func(*Step)

// Header adds a response header value.
func Header(key, value string) StepOption {
	return func(s *Step) { s.header.Add(key, value) }
}

// Respond is a Step that returns a response with the given status and body. Each call that
// consumes the step gets its own response, whose Body is a fresh in-memory reader of the body and
// whose Request is the request that was sent.
func Respond(status int, body string, opts ...StepOption) Step {
	s := Step{status: status, header: http.Header{}, body: body}
	for _, opt := range opts {
		opt(&s)
	}
	return s
}

// Fail is a Step that returns err, with a nil response.
func Fail(err error) Step {
	return Step{err: err}
}

func (s Step) response(req *http.Request) *http.Response {
	return &http.Response{
		Status:        strconv.Itoa(s.status) + " " + http.StatusText(s.status),
		StatusCode:    s.status,
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        s.header.Clone(),
		Body:          &ctxBody{Reader: bytes.NewReader([]byte(s.body)), ctx: req.Context()},
		ContentLength: int64(len(s.body)),
		Request:       req,
	}
}

// ctxBody is an in-memory response body whose Read fails with the request context's error once the
// context has ended.
type ctxBody struct {
	io.Reader
	ctx context.Context
}

func (b *ctxBody) Read(p []byte) (int, error) {
	if err := b.ctx.Err(); err != nil {
		return 0, err
	}
	return b.Reader.Read(p)
}

func (*ctxBody) Close() error { return nil }

// A Transport replays its Steps in order, one per call, and records the requests it receives. It
// is safe for concurrent use; under concurrency the steps are handed out in the order the calls
// take the lock.
//
// It meets the obligations of httpclient.Transport: it never modifies the request beyond reading
// and closing its body, and it does not return a response for a request whose context has ended.
// A response body it returns is an in-memory reader whose Read returns the request context's error
// once the context has ended.
type Transport struct {
	tb    testing.TB
	steps []Step

	mu       sync.Mutex
	next     int
	requests []*http.Request
	bodies   [][]byte
}

// New returns a Transport that replays steps. It registers a cleanup on tb that reports an error
// when steps remain unused, so a script longer than the code under test needs fails the test.
func New(tb testing.TB, steps ...Step) *Transport {
	tb.Helper()
	t := &Transport{tb: tb, steps: steps}
	tb.Cleanup(t.AssertDone)
	return t
}

// RoundTrip returns the next step's outcome.
//
// A request whose context has ended returns the context's error; it consumes no step and is not
// recorded. A call past the last step reports an error on the test, with Errorf so the call is safe
// off the test goroutine, and returns an error describing the call so the caller does not panic;
// the body is not read and the call is not recorded. Otherwise the request is recorded with its
// body read in full and closed. A body read that fails, or a context that ends during the read,
// returns an error and consumes no step; the error is the context's once the context has ended. The method and the URL's scheme, host and path are all the
// error and the report say of the request: userinfo, query and fragment are left out.
func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	if err := ctx.Err(); err != nil {
		closeBody(req)
		return nil, err
	}

	if err := t.exhausted(req); err != nil {
		closeBody(req)
		return nil, err
	}

	var body []byte
	if req.Body != nil {
		var err error
		body, err = readBody(ctx, req.Body)
		if err != nil {
			// A read that fails because the context ended reports the context's error.
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}

			return nil, err
		}
	}

	t.mu.Lock()
	// The read result and ctx.Done can be ready together, and select may pick the result. The
	// body is already closed by readBody.
	if err := ctx.Err(); err != nil {
		t.mu.Unlock()
		return nil, err
	}
	if t.next >= len(t.steps) {
		t.mu.Unlock()
		return nil, t.report(req)
	}
	step := t.steps[t.next]
	t.next++
	t.requests = append(t.requests, req.Clone(ctx))
	t.bodies = append(t.bodies, body)
	t.mu.Unlock()

	if step.err != nil {
		return nil, step.err
	}
	return step.response(req), nil
}

// exhausted reports the call as unscripted, without consuming a step, when every step is used. A
// call whose context has ended by the time it holds the lock returns the context's error and is
// not reported.
func (t *Transport) exhausted(req *http.Request) error {
	t.mu.Lock()
	if err := req.Context().Err(); err != nil {
		t.mu.Unlock()
		return err
	}
	done := t.next >= len(t.steps)
	t.mu.Unlock()
	if !done {
		return nil
	}
	return t.report(req)
}

// report fails the test for an unscripted call and returns the error that describes it.
func (t *Transport) report(req *http.Request) error {
	err := fmt.Errorf("httpclienttest: unscripted call to %s %s: the script has %d step(s), all used", req.Method, redactedURL(req.URL), len(t.steps))
	t.tb.Helper()
	t.tb.Errorf("%v", err)
	return err
}

// redactedURL formats the scheme, host and path of u and nothing else: userinfo, query, fragment
// and opaque data may carry credentials.
func redactedURL(u *url.URL) string {
	if u == nil {
		return ""
	}
	return (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path}).String()
}

func closeBody(req *http.Request) {
	if req.Body != nil {
		_ = req.Body.Close()
	}
}

// readBody reads body in full and closes it. When ctx ends first it closes body to unblock the
// reader, waits for it and returns the context's error.
func readBody(ctx context.Context, body io.ReadCloser) ([]byte, error) {
	type result struct {
		b   []byte
		err error
	}
	ch := make(chan result, 1)
	go func() {
		b, err := io.ReadAll(body)
		ch <- result{b, err}
	}()

	select {
	case r := <-ch:
		_ = body.Close()
		if r.err != nil {
			return nil, fmt.Errorf("httpclienttest: read request body: %w", r.err)
		}
		return r.b, nil
	case <-ctx.Done():
		_ = body.Close()
		<-ch
		return nil, ctx.Err()
	}
}

// Calls is the number of requests that consumed a step.
func (t *Transport) Calls() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.next
}

// Requests returns clones of the recorded requests in call order. Each clone's Body is nil: the
// bytes are in Bodies, at the same index.
func (t *Transport) Requests() []*http.Request {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]*http.Request, len(t.requests))
	for i, r := range t.requests {
		c := r.Clone(r.Context())
		c.Body = nil
		out[i] = c
	}
	return out
}

// Bodies returns the request bodies read in full, in call order, aligned with Requests. A request
// without a body has a nil entry.
func (t *Transport) Bodies() [][]byte {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([][]byte, len(t.bodies))
	for i, b := range t.bodies {
		out[i] = bytes.Clone(b)
	}
	return out
}

// AssertDone reports an error on the test when scripted steps remain unused. New registers it as
// a cleanup; calling it earlier checks a mid-test point.
func (t *Transport) AssertDone() {
	t.tb.Helper()
	t.mu.Lock()
	used, total := t.next, len(t.steps)
	t.mu.Unlock()
	if used < total {
		t.tb.Errorf("httpclienttest: %d of %d scripted step(s) unused", total-used, total)
	}
}
