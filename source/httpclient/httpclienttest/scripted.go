package httpclienttest

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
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
// consumes the step gets its own response, whose Body is a fresh io.NopCloser over the body and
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
		Body:          io.NopCloser(bytes.NewReader([]byte(s.body))),
		ContentLength: int64(len(s.body)),
		Request:       req,
	}
}

// A Transport replays its Steps in order, one per call, and records the requests it receives. It
// is safe for concurrent use; under concurrency the steps are handed out in the order the calls
// take the lock.
//
// It meets the obligations of httpclient.Transport: it never modifies the request beyond reading
// and closing its body, and it does not return a response for a request whose context has ended.
// A response body it returns is an in-memory reader that ignores the request's context, so ending
// the context after RoundTrip returns does not end a read of the body.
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
// recorded. Otherwise the request is recorded with its body read in full and closed. A call past
// the last step reports an error on the test, with Errorf so the call is safe off the test
// goroutine, and returns an error describing the call so the caller does not panic; such a call is
// not recorded.
func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := req.Context().Err(); err != nil {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}

	var body []byte
	if req.Body != nil {
		var err error
		body, err = io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("httpclienttest: read request body: %w", err)
		}
	}

	t.mu.Lock()
	if t.next >= len(t.steps) {
		n := len(t.steps)
		t.mu.Unlock()
		err := fmt.Errorf("httpclienttest: unscripted call to %s %s: the script has %d step(s), all used", req.Method, req.URL, n)
		t.tb.Helper()
		t.tb.Errorf("%v", err)
		return nil, err
	}
	step := t.steps[t.next]
	t.next++
	t.requests = append(t.requests, req.Clone(req.Context()))
	t.bodies = append(t.bodies, body)
	t.mu.Unlock()

	if step.err != nil {
		return nil, step.err
	}
	return step.response(req), nil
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
