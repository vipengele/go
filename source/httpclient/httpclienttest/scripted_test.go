package httpclienttest_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.vipengele.org/httpclient"
	"go.vipengele.org/httpclient/httpclienttest"
)

var _ httpclient.Transport = (*httpclienttest.Transport)(nil)

// fakeTB captures Errorf and Cleanup instead of failing the real test.
type fakeTB struct {
	testing.TB
	mu       sync.Mutex
	errs     []string
	cleanups []func()
}

func (f *fakeTB) Helper() {}

func (f *fakeTB) Errorf(format string, args ...any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.errs = append(f.errs, strings.TrimSpace(fmt.Sprintf(format, args...)))
}

func (f *fakeTB) Cleanup(fn func()) { f.cleanups = append(f.cleanups, fn) }

func (f *fakeTB) runCleanups() {
	for i := len(f.cleanups) - 1; i >= 0; i-- {
		f.cleanups[i]()
	}
}

func newReq(t *testing.T, method, body string) *http.Request {
	t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, "http://example.test/p", r)
	if err != nil {
		t.Fatal(err)
	}
	return req
}

func TestStepsReplayInOrder(t *testing.T) {
	tr := httpclienttest.New(t,
		httpclienttest.Respond(200, "one", httpclienttest.Header("X-A", "1")),
		httpclienttest.Respond(404, "two"),
	)
	for i, want := range []struct {
		status int
		body   string
	}{{200, "one"}, {404, "two"}} {
		req := newReq(t, http.MethodGet, "")
		resp, err := tr.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != want.status || string(b) != want.body {
			t.Fatalf("call %d: got %d %q", i, resp.StatusCode, b)
		}
		if resp.Request != req {
			t.Fatalf("call %d: response Request is not the sent request", i)
		}
		if i == 0 && resp.Header.Get("X-A") != "1" {
			t.Fatalf("header missing: %v", resp.Header)
		}
	}
	if tr.Calls() != 2 {
		t.Fatalf("Calls = %d", tr.Calls())
	}
}

func TestFailStepReturnsErrorAndNilResponse(t *testing.T) {
	boom := errors.New("boom")
	tr := httpclienttest.New(t, httpclienttest.Fail(boom), httpclienttest.Respond(204, ""))
	resp, err := tr.RoundTrip(newReq(t, http.MethodGet, ""))
	if !errors.Is(err, boom) || resp != nil {
		t.Fatalf("got %v, %v", resp, err)
	}
	if _, err := tr.RoundTrip(newReq(t, http.MethodGet, "")); err != nil {
		t.Fatal(err)
	}
}

func TestRecordsRequestsAndBodies(t *testing.T) {
	tr := httpclienttest.New(t, httpclienttest.Respond(200, ""), httpclienttest.Respond(200, ""))
	if _, err := tr.RoundTrip(newReq(t, http.MethodPost, "payload")); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.RoundTrip(newReq(t, http.MethodGet, "")); err != nil {
		t.Fatal(err)
	}
	reqs, bodies := tr.Requests(), tr.Bodies()
	if len(reqs) != 2 || len(bodies) != 2 {
		t.Fatalf("recorded %d requests, %d bodies", len(reqs), len(bodies))
	}
	if reqs[0].Method != http.MethodPost || string(bodies[0]) != "payload" {
		t.Fatalf("first: %s %q", reqs[0].Method, bodies[0])
	}
	if reqs[1].Method != http.MethodGet || bodies[1] != nil {
		t.Fatalf("second: %s %q", reqs[1].Method, bodies[1])
	}
	bodies[0][0] = 'X'
	if string(tr.Bodies()[0]) != "payload" {
		t.Fatal("Bodies exposes internal storage")
	}
}

func TestDoesNotModifyRequest(t *testing.T) {
	tr := httpclienttest.New(t, httpclienttest.Respond(200, ""))
	req := newReq(t, http.MethodPost, "x")
	body := req.Body
	if _, err := tr.RoundTrip(req); err != nil {
		t.Fatal(err)
	}
	if req.Body != body || req.Method != http.MethodPost || req.URL.String() != "http://example.test/p" {
		t.Fatal("request was modified")
	}
}

func TestOverCallReportsAndReturnsError(t *testing.T) {
	ftb := &fakeTB{}
	tr := httpclienttest.New(ftb, httpclienttest.Respond(200, ""))
	if _, err := tr.RoundTrip(newReq(t, http.MethodGet, "")); err != nil {
		t.Fatal(err)
	}
	resp, err := tr.RoundTrip(newReq(t, http.MethodGet, ""))
	if err == nil || resp != nil {
		t.Fatalf("got %v, %v", resp, err)
	}
	if len(ftb.errs) != 1 {
		t.Fatalf("Errorf calls = %d", len(ftb.errs))
	}
	if tr.Calls() != 1 || len(tr.Requests()) != 1 {
		t.Fatal("over-call was counted or recorded")
	}
}

func TestUnusedStepsFailAtCleanup(t *testing.T) {
	ftb := &fakeTB{}
	tr := httpclienttest.New(ftb, httpclienttest.Respond(200, ""), httpclienttest.Respond(200, ""))
	if _, err := tr.RoundTrip(newReq(t, http.MethodGet, "")); err != nil {
		t.Fatal(err)
	}
	ftb.runCleanups()
	if len(ftb.errs) != 1 {
		t.Fatalf("Errorf calls = %d", len(ftb.errs))
	}

	ok := &fakeTB{}
	done := httpclienttest.New(ok)
	done.AssertDone()
	ok.runCleanups()
	if len(ok.errs) != 0 {
		t.Fatalf("unexpected errors: %v", ok.errs)
	}
}

func TestEndedContextReturnsItsErrorWithoutConsumingAStep(t *testing.T) {
	tr := httpclienttest.New(t, httpclienttest.Respond(200, ""))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://example.test/", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := tr.RoundTrip(req)
	if !errors.Is(err, context.Canceled) || resp != nil {
		t.Fatalf("got %v, %v", resp, err)
	}
	if tr.Calls() != 0 || len(tr.Requests()) != 0 {
		t.Fatal("cancelled call consumed a step or was recorded")
	}
	if _, err := tr.RoundTrip(newReq(t, http.MethodGet, "")); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentUse(t *testing.T) {
	const n = 50
	steps := make([]httpclienttest.Step, n)
	for i := range steps {
		steps[i] = httpclienttest.Respond(200, "ok")
	}
	tr := httpclienttest.New(t, steps...)
	var wg sync.WaitGroup
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := tr.RoundTrip(newReq(t, http.MethodPost, "b"))
			if err != nil {
				t.Error(err)
				return
			}
			_ = resp.Body.Close()
			_ = tr.Requests()
			_ = tr.Bodies()
		}()
	}
	wg.Wait()
	if tr.Calls() != n || len(tr.Requests()) != n {
		t.Fatalf("Calls = %d, requests = %d", tr.Calls(), len(tr.Requests()))
	}
}

func TestResponseBodyReadFailsOnceTheRequestContextEnds(t *testing.T) {
	tr := httpclienttest.New(t, httpclienttest.Respond(200, "payload"))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://example.test/", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if _, err := io.ReadAll(resp.Body); !errors.Is(err, context.Canceled) {
		t.Fatalf("read error = %v, want context.Canceled", err)
	}
	_ = resp.Body.Close()
}

func TestCancelDuringRequestBodyReadReturnsWithoutConsumingAStep(t *testing.T) {
	tr := httpclienttest.New(t, httpclienttest.Respond(200, ""))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pr, pw := io.Pipe()
	defer func() { _ = pw.Close() }()
	reading := &signalReader{ReadCloser: pr, started: make(chan struct{})}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://example.test/", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Body = reading

	type result struct {
		resp *http.Response
		err  error
	}
	done := make(chan result, 1)
	go func() {
		resp, err := tr.RoundTrip(req)
		done <- result{resp, err}
	}()
	select {
	case <-reading.started:
	case <-time.After(5 * time.Second):
		t.Fatal("RoundTrip never started reading the request body")
	}
	cancel()

	select {
	case r := <-done:
		if !errors.Is(r.err, context.Canceled) || r.resp != nil {
			t.Fatalf("got %v, %v", r.resp, r.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RoundTrip blocked in the request body read after cancellation")
	}
	if tr.Calls() != 0 || len(tr.Requests()) != 0 {
		t.Fatal("cancelled call consumed a step or was recorded")
	}
	if _, err := tr.RoundTrip(newReq(t, http.MethodGet, "")); err != nil {
		t.Fatal(err)
	}
}

// signalReader closes started when its first Read is called.
type signalReader struct {
	io.ReadCloser
	once    sync.Once
	started chan struct{}
}

func (s *signalReader) Read(p []byte) (int, error) {
	s.once.Do(func() { close(s.started) })
	return s.ReadCloser.Read(p)
}

// cancelOnClose returns its data, then EOF, and cancels its context when it is closed, after the
// read has returned and before RoundTrip takes the lock to consume a step.
type cancelOnClose struct {
	cancel context.CancelFunc
	done   bool
	closes atomic.Int32
}

func (c *cancelOnClose) Read(p []byte) (int, error) {
	if c.done {
		return 0, io.EOF
	}
	c.done = true
	return copy(p, "data"), nil
}

func (c *cancelOnClose) Close() error {
	c.closes.Add(1)
	c.cancel()
	return nil
}

func TestContextEndedAsTheBodyReadReturnsConsumesNoStep(t *testing.T) {
	tr := httpclienttest.New(t, httpclienttest.Respond(200, ""))
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://example.test/", nil)
	if err != nil {
		t.Fatal(err)
	}
	body := &cancelOnClose{cancel: cancel}
	req.Body = body
	resp, err := tr.RoundTrip(req)
	if !errors.Is(err, context.Canceled) || resp != nil {
		t.Fatalf("got %v, %v", resp, err)
	}
	if tr.Calls() != 0 || len(tr.Requests()) != 0 || len(tr.Bodies()) != 0 {
		t.Fatal("call with an ended context consumed a step or was recorded")
	}
	if n := body.closes.Load(); n != 1 {
		t.Fatalf("body closed %d times, want once", n)
	}
	if _, err := tr.RoundTrip(newReq(t, http.MethodGet, "")); err != nil {
		t.Fatal(err)
	}
}

// cancelAndFail cancels its context and fails its Read.
type cancelAndFail struct {
	cancel context.CancelFunc
}

func (c *cancelAndFail) Read([]byte) (int, error) {
	c.cancel()
	return 0, errors.New("read failed")
}

func (*cancelAndFail) Close() error { return nil }

func TestBodyReadFailingAsTheContextEndsReturnsTheContextError(t *testing.T) {
	tr := httpclienttest.New(t, httpclienttest.Respond(200, ""))
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://example.test/", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Body = &cancelAndFail{cancel: cancel}
	resp, err := tr.RoundTrip(req)
	if !errors.Is(err, context.Canceled) || resp != nil {
		t.Fatalf("got %v, %v, want context.Canceled", resp, err)
	}
	if tr.Calls() != 0 {
		t.Fatalf("Calls = %d", tr.Calls())
	}
	if _, err := tr.RoundTrip(newReq(t, http.MethodGet, "")); err != nil {
		t.Fatal(err)
	}
}

// endingContext is a context that has not ended the first time Err is called and has ended on
// every later call.
type endingContext struct {
	context.Context
	calls atomic.Int32
}

func (c *endingContext) Err() error {
	if c.calls.Add(1) == 1 {
		return nil
	}
	return context.Canceled
}

func TestContextEndedBeforeTheExhaustedCheckIsNotReported(t *testing.T) {
	ftb := &fakeTB{}
	tr := httpclienttest.New(ftb)
	ctx := &endingContext{Context: context.Background()}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://example.test/", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := tr.RoundTrip(req)
	if !errors.Is(err, context.Canceled) || resp != nil {
		t.Fatalf("got %v, %v, want context.Canceled", resp, err)
	}
	if len(ftb.errs) != 0 {
		t.Fatalf("a call with an ended context was reported: %v", ftb.errs)
	}
}

type errBody struct{}

func (errBody) Read([]byte) (int, error) { return 0, errors.New("read failed") }
func (errBody) Close() error             { return nil }

func TestExhaustedScriptIsReportedWhenTheBodyReadFails(t *testing.T) {
	ftb := &fakeTB{}
	tr := httpclienttest.New(ftb, httpclienttest.Respond(200, ""))
	if _, err := tr.RoundTrip(newReq(t, http.MethodGet, "")); err != nil {
		t.Fatal(err)
	}
	req := newReq(t, http.MethodPost, "")
	req.Body = errBody{}
	resp, err := tr.RoundTrip(req)
	if err == nil || resp != nil || !strings.Contains(err.Error(), "unscripted call") {
		t.Fatalf("got %v, %v", resp, err)
	}
	if len(ftb.errs) != 1 {
		t.Fatalf("Errorf calls = %d", len(ftb.errs))
	}
}

func TestFailedBodyReadConsumesNoStep(t *testing.T) {
	tr := httpclienttest.New(t, httpclienttest.Respond(200, ""))
	req := newReq(t, http.MethodPost, "")
	req.Body = errBody{}
	if _, err := tr.RoundTrip(req); err == nil {
		t.Fatal("want a read error")
	}
	if tr.Calls() != 0 {
		t.Fatalf("Calls = %d", tr.Calls())
	}
	if _, err := tr.RoundTrip(newReq(t, http.MethodGet, "")); err != nil {
		t.Fatal(err)
	}
}

func TestUnscriptedCallOmitsUserinfoQueryAndFragment(t *testing.T) {
	ftb := &fakeTB{}
	tr := httpclienttest.New(ftb)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://user:pass@example.test/p?token=abc#frag", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = tr.RoundTrip(req)
	if err == nil {
		t.Fatal("want an error")
	}
	if len(ftb.errs) != 1 {
		t.Fatalf("Errorf calls = %d", len(ftb.errs))
	}
	for _, text := range []string{err.Error(), ftb.errs[0]} {
		for _, secret := range []string{"user", "pass", "token", "abc", "frag"} {
			if strings.Contains(text, secret) {
				t.Errorf("%q contains %q", text, secret)
			}
		}
		if !strings.Contains(text, "http://example.test/p") {
			t.Errorf("%q does not name the call", text)
		}
	}
}

func TestUnscriptedCallOmitsTheOpaqueDataOfTheURL(t *testing.T) {
	ftb := &fakeTB{}
	tr := httpclienttest.New(ftb)
	req := newReq(t, http.MethodGet, "")
	req.URL.Scheme = "mailto"
	req.URL.Host = ""
	req.URL.Path = ""
	req.URL.Opaque = "user:secret@example.test"
	_, err := tr.RoundTrip(req)
	if err == nil {
		t.Fatal("want an error")
	}
	for _, text := range []string{err.Error(), ftb.errs[0]} {
		if strings.Contains(text, "secret") {
			t.Errorf("%q contains the opaque data", text)
		}
	}
}

// helperTB counts Helper calls and captures Errorf and Cleanup.
type helperTB struct {
	testing.TB
	helpers  int
	errs     []string
	cleanups []func()
}

func (h *helperTB) Helper() { h.helpers++ }

func (h *helperTB) Errorf(format string, args ...any) {
	h.errs = append(h.errs, fmt.Sprintf(format, args...))
}

func (h *helperTB) Cleanup(fn func()) { h.cleanups = append(h.cleanups, fn) }

func TestHelperMarkedByNewOverCallAndAssertDone(t *testing.T) {
	tb := &helperTB{}
	tr := httpclienttest.New(tb, httpclienttest.Respond(200, ""))
	if tb.helpers == 0 {
		t.Error("New did not call Helper")
	}

	tb.helpers = 0
	tr.AssertDone()
	if tb.helpers == 0 {
		t.Error("AssertDone did not call Helper")
	}

	resp, err := tr.RoundTrip(newReq(t, "GET", ""))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()

	tb.helpers = 0
	if _, err := tr.RoundTrip(newReq(t, "GET", "")); err == nil {
		t.Fatal("over-call returned no error")
	}
	if tb.helpers == 0 {
		t.Error("the over-call report did not call Helper")
	}
}

func TestAssertDoneCountsUnusedSteps(t *testing.T) {
	for used, want := range map[int]string{
		1: "httpclienttest: 2 of 3 scripted step(s) unused",
		2: "httpclienttest: 1 of 3 scripted step(s) unused",
	} {
		tb := &helperTB{}
		tr := httpclienttest.New(tb,
			httpclienttest.Respond(200, ""), httpclienttest.Respond(200, ""), httpclienttest.Respond(200, ""))
		for range used {
			resp, err := tr.RoundTrip(newReq(t, "GET", ""))
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
		}
		tr.AssertDone()
		if len(tb.errs) != 1 || tb.errs[0] != want {
			t.Errorf("used %d: errors = %q, want [%q]", used, tb.errs, want)
		}
	}
}

// closeRecorder is a request body that records how often it is closed.
type closeRecorder struct {
	io.Reader
	closes atomic.Int32
}

func (c *closeRecorder) Close() error {
	c.closes.Add(1)
	return nil
}

func TestEndedContextClosesTheRequestBody(t *testing.T) {
	tr := httpclienttest.New(t, httpclienttest.Respond(200, ""))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://example.test/", nil)
	if err != nil {
		t.Fatal(err)
	}
	body := &closeRecorder{Reader: strings.NewReader("payload")}
	req.Body = body
	if _, err := tr.RoundTrip(req); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if n := body.closes.Load(); n != 1 {
		t.Fatalf("body closed %d times, want once", n)
	}
	if _, err := tr.RoundTrip(newReq(t, http.MethodGet, "")); err != nil {
		t.Fatal(err)
	}
}

func TestUnscriptedCallClosesTheRequestBody(t *testing.T) {
	ftb := &fakeTB{}
	tr := httpclienttest.New(ftb)
	req := newReq(t, http.MethodPost, "")
	body := &closeRecorder{Reader: strings.NewReader("payload")}
	req.Body = body
	if _, err := tr.RoundTrip(req); err == nil || !strings.Contains(err.Error(), "unscripted call") {
		t.Fatalf("err = %v, want an unscripted call", err)
	}
	if n := body.closes.Load(); n != 1 {
		t.Fatalf("body closed %d times, want once", n)
	}
	if len(ftb.errs) != 1 {
		t.Fatalf("Errorf calls = %d", len(ftb.errs))
	}
}

func TestResponseBodyReadAfterTheContextEndsReturnsNoBytes(t *testing.T) {
	tr := httpclienttest.New(t, httpclienttest.Respond(200, "payload"))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://example.test/", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	cancel()
	buf := make([]byte, 16)
	n, err := resp.Body.Read(buf)
	if n != 0 || !errors.Is(err, context.Canceled) {
		t.Fatalf("Read = %d, %v, want 0, context.Canceled", n, err)
	}
}

func TestContextEndedInTheExhaustedCheckReleasesTheTransport(t *testing.T) {
	ftb := &fakeTB{}
	tr := httpclienttest.New(ftb)
	ctx := &endingContext{Context: context.Background()}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://example.test/", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tr.RoundTrip(req); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	calls := make(chan int, 1)
	go func() { calls <- tr.Calls() }()
	select {
	case n := <-calls:
		if n != 0 {
			t.Fatalf("Calls = %d, want 0", n)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the Transport stays locked after a call whose context ended in the exhausted check")
	}
}

// gatedBody signals started on its first Read and then blocks until release is closed, so a
// RoundTrip reading it has already passed the exhausted check.
type gatedBody struct {
	once    sync.Once
	started chan struct{}
	release chan struct{}
	done    bool
}

func (g *gatedBody) Read(p []byte) (int, error) {
	g.once.Do(func() { close(g.started) })
	<-g.release
	if g.done {
		return 0, io.EOF
	}
	g.done = true
	return copy(p, "data"), nil
}

func (*gatedBody) Close() error { return nil }

func TestCallsPastTheExhaustedCheckRaceForTheLastStep(t *testing.T) {
	ftb := &fakeTB{}
	tr := httpclienttest.New(ftb, httpclienttest.Respond(200, ""))
	release := make(chan struct{})
	bodies := []*gatedBody{
		{started: make(chan struct{}), release: release},
		{started: make(chan struct{}), release: release},
	}

	errs := make(chan error, len(bodies))
	for _, body := range bodies {
		req := newReq(t, http.MethodPost, "")
		req.Body = body
		go func() {
			resp, err := tr.RoundTrip(req)
			if resp != nil {
				_ = resp.Body.Close()
			}
			errs <- err
		}()
	}
	for _, body := range bodies {
		select {
		case <-body.started:
		case <-time.After(5 * time.Second):
			t.Fatal("RoundTrip never started reading the request body")
		}
	}
	close(release)

	var failed []error
	for range bodies {
		if err := <-errs; err != nil {
			failed = append(failed, err)
		}
	}
	if len(failed) != 1 || !strings.Contains(failed[0].Error(), "unscripted call") {
		t.Fatalf("errors = %v, want one unscripted call", failed)
	}
	if len(ftb.errs) != 1 {
		t.Fatalf("Errorf calls = %d, want 1", len(ftb.errs))
	}
	if tr.Calls() != 1 || len(tr.Requests()) != 1 {
		t.Fatalf("Calls = %d, requests = %d, want 1", tr.Calls(), len(tr.Requests()))
	}
}

// slowCloseBody blocks its Read until Close, then returns only after a delay, and records that the
// Read has returned.
type slowCloseBody struct {
	once     sync.Once
	started  chan struct{}
	closed   chan struct{}
	closing  sync.Once
	finished atomic.Bool
}

func (s *slowCloseBody) Read([]byte) (int, error) {
	s.once.Do(func() { close(s.started) })
	<-s.closed
	time.Sleep(20 * time.Millisecond)
	s.finished.Store(true)
	return 0, io.ErrClosedPipe
}

func (s *slowCloseBody) Close() error {
	s.closing.Do(func() { close(s.closed) })
	return nil
}

func TestCancelDuringRequestBodyReadWaitsForTheReader(t *testing.T) {
	tr := httpclienttest.New(t, httpclienttest.Respond(200, ""))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://example.test/", nil)
	if err != nil {
		t.Fatal(err)
	}
	body := &slowCloseBody{started: make(chan struct{}), closed: make(chan struct{})}
	req.Body = body

	errs := make(chan error, 1)
	go func() {
		_, err := tr.RoundTrip(req)
		errs <- err
	}()
	select {
	case <-body.started:
	case <-time.After(5 * time.Second):
		t.Fatal("RoundTrip never started reading the request body")
	}
	cancel()

	if err := <-errs; !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if !body.finished.Load() {
		t.Fatal("RoundTrip returned while the request body was still being read")
	}
	if _, err := tr.RoundTrip(newReq(t, http.MethodGet, "")); err != nil {
		t.Fatal(err)
	}
}
