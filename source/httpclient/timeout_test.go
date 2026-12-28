package httpclient

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"go.vipengele.org/commons/clock/clocktest"
	"go.vipengele.org/httpclient/httpclienttest"
	"go.vipengele.org/resilience"
)

// newTimeout returns a timeout policy named "deadline" of one second on clk.
func newTimeout(t *testing.T, clk *clocktest.Manual) resilience.Policy {
	t.Helper()

	p, err := resilience.NewTimeout("deadline", time.Second, resilience.WithClock(clk))
	if err != nil {
		t.Fatal(err)
	}

	return p
}

// timeoutChain returns engine behind the timeout Filter of p and then filters.
func timeoutChain(t *testing.T, p resilience.Policy, engine Transport, filters ...Filter) Transport {
	t.Helper()

	f, err := TimeoutFilter(p)
	if err != nil {
		t.Fatal(err)
	}

	tr, err := NewChain(engine, append([]Filter{f}, filters...)...)
	if err != nil {
		t.Fatal(err)
	}

	return tr
}

// waitPending waits until clk has n timers or sleeps pending.
func waitPending(clk *clocktest.Manual, n int) {
	for clk.Pending() != n {
		time.Sleep(time.Millisecond)
	}
}

// blockingEngine answers each request once its context ends, with the context's error.
type blockingEngine struct{}

func (blockingEngine) RoundTrip(req *http.Request) (*http.Response, error) {
	<-req.Context().Done()

	return nil, req.Context().Err()
}

// readWriteBody is a response body that is also an io.Writer and can half-close, as the body of a
// 101 Switching Protocols response is.
type readWriteBody struct {
	io.Reader
	io.Writer
}

func (*readWriteBody) Close() error { return nil }

func (*readWriteBody) CloseWrite() error { return nil }

func TestTimeoutFilterNameAndOrder(t *testing.T) {
	t.Parallel()

	f, err := TimeoutFilter(newTimeout(t, clocktest.New(retryStart())))
	if err != nil {
		t.Fatal(err)
	}

	if f.Name() != "deadline/timeout" || f.Order() != OrderTimeout {
		t.Errorf("filter = %q at %d; want %q at %d", f.Name(), f.Order(), "deadline/timeout", OrderTimeout)
	}
}

func TestTimeoutFilterRefusesANilOrOtherPolicy(t *testing.T) {
	t.Parallel()

	var cfgErr *ConfigError

	if _, err := TimeoutFilter(nil); !errors.As(err, &cfgErr) {
		t.Errorf("nil policy: err = %v; want a *ConfigError", err)
	}

	if _, err := TimeoutFilter(newLimiter(t)); !errors.As(err, &cfgErr) {
		t.Errorf("rate limiter: err = %v; want a *ConfigError", err)
	}
}

func TestTimeoutFilterKeepsTheBodyReadableUntilClose(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	engine := httpclienttest.New(t, httpclienttest.Respond(http.StatusOK, "hello"))
	req := newRetryRequest(t, t.Context(), http.MethodGet, nil)

	resp, err := timeoutChain(t, newTimeout(t, clk), engine).RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}

	sent := engine.Requests()[0]
	if sent.Context() == req.Context() {
		t.Error("the request was sent under the caller's context; want a clone under the deadline")
	}

	b, err := io.ReadAll(resp.Body)
	if err != nil || string(b) != "hello" {
		t.Errorf("body = %q, %v; want %q", b, err, "hello")
	}

	if clk.Pending() != 1 {
		t.Errorf("pending = %d before Close; want the deadline pending", clk.Pending())
	}

	_ = resp.Body.Close()

	if clk.Pending() != 0 {
		t.Errorf("pending = %d after Close; want the deadline ended", clk.Pending())
	}
}

func TestTimeoutFilterFailsABodyReadOnceTheDeadlinePasses(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	engine := httpclienttest.New(t, httpclienttest.Respond(http.StatusOK, "hello"))

	resp, err := timeoutChain(t, newTimeout(t, clk), engine).RoundTrip(newRetryRequest(t, t.Context(), http.MethodGet, nil))
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = resp.Body.Close() }()

	clk.Advance(time.Second)

	_, err = io.ReadAll(resp.Body)

	var refusal *resilience.RefusalError
	if !errors.As(err, &refusal) || refusal.Reason != resilience.ReasonTimeout {
		t.Errorf("read err = %v; want the timeout refusal", err)
	}

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("read err = %v; want it to match context.DeadlineExceeded", err)
	}
}

func TestTimeoutFilterKeepsANonContextReadErrorBesideTheRefusal(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	reset := errors.New("connection reset")
	engine := TransportFunc(func(req *http.Request) (*http.Response, error) {
		body := &closeTrackedBody{Reader: &failingReader{err: reset}}

		return &http.Response{StatusCode: http.StatusOK, Body: body, Request: req}, nil
	})

	resp, err := timeoutChain(t, newTimeout(t, clk), engine).RoundTrip(newRetryRequest(t, t.Context(), http.MethodGet, nil))
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = resp.Body.Close() }()

	if _, err := io.ReadAll(resp.Body); !errors.Is(err, reset) {
		t.Errorf("read err before the deadline = %v; want the read error unchanged", err)
	}

	clk.Advance(time.Second)

	_, err = io.ReadAll(resp.Body)

	var refusal *resilience.RefusalError
	if !errors.As(err, &refusal) || !errors.Is(err, reset) {
		t.Errorf("read err after the deadline = %v; want the refusal and the read error", err)
	}
}

// failingReader fails every read with err.
type failingReader struct {
	err error
}

func (r *failingReader) Read([]byte) (int, error) {
	return 0, r.err
}

func TestTimeoutFilterDoesNotReadTheCallersCancellationAsATimeout(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	engine := httpclienttest.New(t, httpclienttest.Respond(http.StatusOK, "hello"))
	ctx, cancel := context.WithCancel(t.Context())

	resp, err := timeoutChain(t, newTimeout(t, clk), engine).RoundTrip(newRetryRequest(t, ctx, http.MethodGet, nil))
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = resp.Body.Close() }()

	cancel()

	_, err = io.ReadAll(resp.Body)

	var refusal *resilience.RefusalError
	if errors.As(err, &refusal) || !errors.Is(err, context.Canceled) {
		t.Errorf("read err = %v; want context.Canceled and no refusal", err)
	}
}

func TestTimeoutFilterRefusesARequestWhoseDeadlinePassesBeforeTheResponse(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	engine := blockingEngine{}
	tr := timeoutChain(t, newTimeout(t, clk), engine)

	type result struct {
		resp *http.Response
		err  error
	}

	done := make(chan result, 1)

	go func() {
		resp, err := tr.RoundTrip(newRetryRequest(t, t.Context(), http.MethodGet, nil))
		done <- result{resp, err}
	}()

	waitPending(clk, 1)
	clk.Advance(time.Second)

	r := <-done

	var refusal *resilience.RefusalError
	if r.resp != nil || !errors.As(r.err, &refusal) || refusal.Reason != resilience.ReasonTimeout {
		t.Errorf("RoundTrip = %v, %v; want a nil response and the timeout refusal", r.resp, r.err)
	}
}

func TestTimeoutFilterReturnsTheCallersCancellationBeforeTheResponse(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	engine := blockingEngine{}
	tr := timeoutChain(t, newTimeout(t, clk), engine)
	ctx, cancel := context.WithCancel(t.Context())

	done := make(chan error, 1)

	go func() {
		resp, err := tr.RoundTrip(newRetryRequest(t, ctx, http.MethodGet, nil))
		if resp != nil {
			err = errors.New("a response was returned")
		}
		done <- err
	}()

	waitPending(clk, 1)
	cancel()

	err := <-done

	var refusal *resilience.RefusalError
	if errors.As(err, &refusal) || !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v; want context.Canceled and no refusal", err)
	}

	if clk.Pending() != 0 {
		t.Errorf("pending = %d; want the deadline ended", clk.Pending())
	}
}

func TestTimeoutFilterEndsTheDeadlineOnANilResponse(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	engine := TransportFunc(func(*http.Request) (*http.Response, error) { return nil, nil })

	resp, err := timeoutChain(t, newTimeout(t, clk), engine).RoundTrip(newRetryRequest(t, t.Context(), http.MethodGet, nil))
	if resp != nil || err != nil {
		t.Errorf("RoundTrip = %v, %v; want nil, nil", resp, err)
	}

	if clk.Pending() != 0 {
		t.Errorf("pending = %d; want the deadline ended", clk.Pending())
	}
}

func TestTimeoutFilterKeepsTheWriteSideOfTheBody(t *testing.T) {
	t.Parallel()

	engine := TransportFunc(func(req *http.Request) (*http.Response, error) {
		body := &readWriteBody{Reader: strings.NewReader(""), Writer: io.Discard}

		return &http.Response{StatusCode: http.StatusSwitchingProtocols, Body: body, Request: req}, nil
	})

	resp, err := timeoutChain(t, newTimeout(t, clocktest.New(retryStart())), engine).
		RoundTrip(newRetryRequest(t, t.Context(), http.MethodGet, nil))
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = resp.Body.Close() }()

	if _, ok := resp.Body.(io.ReadWriteCloser); !ok {
		t.Error("body is not an io.ReadWriteCloser")
	}

	if _, ok := resp.Body.(closeWriter); !ok {
		t.Error("body does not half-close")
	}
}

// sendUpgrade sends an upgrade request under ctx to a real server that answers 101 Switching
// Protocols and stays silent, through the timeout Filter of a one-second policy on clk. It returns
// the upgraded connection and a channel that receives once the server sees it closed.
func sendUpgrade(t *testing.T, ctx context.Context, clk *clocktest.Manual) (io.ReadWriteCloser, <-chan struct{}) {
	t.Helper()

	url, closed := upgradeServer(t)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}

	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "x")

	resp, err := timeoutChain(t, newTimeout(t, clk), NewEngine(RedirectPolicy{})).RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = resp.Body.Close() })

	conn, ok := resp.Body.(io.ReadWriteCloser)
	if !ok {
		t.Fatalf("body %T is not an io.ReadWriteCloser", resp.Body)
	}

	return conn, closed
}

// readEndedBy starts a read of conn, calls end, and returns the error the read ends with.
func readEndedBy(t *testing.T, conn io.Reader, end func()) error {
	t.Helper()

	read := make(chan error, 1)

	go func() {
		_, err := conn.Read(make([]byte, 1))
		read <- err
	}()

	end()

	select {
	case err := <-read:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("the read of the silent upgraded connection stayed blocked")

		return nil
	}
}

func TestTimeoutFilterClosesAnUpgradedConnectionAtTheDeadline(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	conn, closed := sendUpgrade(t, t.Context(), clk)

	err := readEndedBy(t, conn, func() { clk.Advance(time.Second) })

	var refusal *resilience.RefusalError
	if !errors.As(err, &refusal) || refusal.Reason != resilience.ReasonTimeout {
		t.Errorf("read err = %v; want the timeout refusal", err)
	}

	if _, err := conn.Write([]byte("ping")); !errors.Is(err, net.ErrClosed) || errors.As(err, &refusal) {
		t.Errorf("write err after the deadline = %v; want net.ErrClosed and no refusal", err)
	}

	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Error("the upgraded connection was not closed at the deadline")
	}
}

// A peer over TLS can answer the close_notify of the context's close with its own before the
// connection is closed, which ends the blocked read with io.EOF.
func TestTimeoutFilterDoesNotEndAnUpgradedReadInEOFWhenTheContextEnds(t *testing.T) {
	t.Parallel()

	for name, end := range map[string]struct {
		refused bool
		by      func(clk *clocktest.Manual, cancel func())
	}{
		"at the deadline":            {true, func(clk *clocktest.Manual, _ func()) { clk.Advance(time.Second) }},
		"by the caller's own cancel": {false, func(_ *clocktest.Manual, cancel func()) { cancel() }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			clk := clocktest.New(retryStart())
			body := &blockingDuplexBody{done: make(chan struct{})}

			resp, err := timeoutChain(t, newTimeout(t, clk), switchingProtocols(body)).
				RoundTrip(newRetryRequest(t, ctx, http.MethodGet, nil))
			if err != nil {
				t.Fatal(err)
			}

			defer func() { _ = resp.Body.Close() }()

			err = readEndedBy(t, resp.Body, func() { end.by(clk, cancel) })

			var refusal *resilience.RefusalError
			if err == nil || errors.Is(err, io.EOF) || errors.As(err, &refusal) != end.refused {
				t.Errorf("read err = %v; want no io.EOF, and the timeout refusal %t", err, end.refused)
			}

			if !end.refused && !errors.Is(err, context.Canceled) {
				t.Errorf("read err = %v; want context.Canceled", err)
			}
		})
	}
}

func TestTimeoutFilterDoesNotReadTheCallersCancellationOfAnUpgradeAsATimeout(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	conn, _ := sendUpgrade(t, ctx, clocktest.New(retryStart()))

	err := readEndedBy(t, conn, cancel)

	var refusal *resilience.RefusalError
	if err == nil || errors.As(err, &refusal) {
		t.Errorf("read err = %v; want an error and no refusal", err)
	}
}

func TestTimeoutFilterEndsTheDeadlineWhenAnUpgradedBodyIsClosed(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		var events []resilience.EventKind

		clk := clocktest.New(retryStart())

		p, err := resilience.NewTimeout("deadline", time.Second, resilience.WithClock(clk),
			resilience.WithListener(func(e resilience.Event) { events = append(events, e.Kind) }))
		if err != nil {
			t.Fatal(err)
		}

		body := &countingBody{}

		resp, err := timeoutChain(t, p, switchingProtocols(body)).
			RoundTrip(newRetryRequest(t, t.Context(), http.MethodGet, nil))
		if err != nil {
			t.Fatal(err)
		}

		if err := resp.Body.Close(); err != nil {
			t.Fatal(err)
		}

		if clk.Pending() != 0 {
			t.Errorf("pending = %d after Close; want the deadline ended", clk.Pending())
		}

		clk.Advance(time.Second)
		synctest.Wait()

		if got := body.closes.Load(); got != 1 {
			t.Errorf("body closed %d times; want 1", got)
		}

		if want := []resilience.EventKind{resilience.EventAttemptStarted, resilience.EventAttemptFinished}; !slices.Equal(events, want) {
			t.Errorf("events = %v; want %v", events, want)
		}
	})
}

func TestTimeoutFilterLeavesAnOrdinaryBodyAndItsEOFAloneAtTheDeadline(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		clk := clocktest.New(retryStart())
		body := &countingBody{}
		engine := TransportFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: body, Request: req}, nil
		})

		resp, err := timeoutChain(t, newTimeout(t, clk), engine).
			RoundTrip(newRetryRequest(t, t.Context(), http.MethodGet, nil))
		if err != nil {
			t.Fatal(err)
		}

		clk.Advance(time.Second)
		synctest.Wait()

		if got := body.closes.Load(); got != 0 {
			t.Errorf("body closed %d times at the deadline; want it left to the caller", got)
		}

		if _, err := resp.Body.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
			t.Errorf("read err after the deadline = %v; want io.EOF", err)
		}

		_ = resp.Body.Close()
	})
}

func TestTimeoutFilterKeepsTrailerValuesTheBodySetsAtEOF(t *testing.T) {
	t.Parallel()

	_, retry := newRetryHarness(t, 2, 0)

	retryFilter, err := RetryFilter(retry)
	if err != nil {
		t.Fatal(err)
	}

	for name, filters := range map[string][]Filter{"alone": nil, "behind a retry": {retryFilter}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			checksum := make(chan string, 1)
			server := newServer(t, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				checksum <- r.Trailer.Get("X-Checksum")
			}))

			trailer := http.Header{"X-Checksum": nil}

			req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, server.URL,
				&trailerBody{data: strings.NewReader("payload"), trailer: trailer})
			if err != nil {
				t.Fatal(err)
			}

			req.ContentLength = -1
			req.Trailer = trailer

			p := newTimeout(t, clocktest.New(retryStart()))

			resp, err := timeoutChain(t, p, NewEngine(RedirectPolicy{}), filters...).RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}

			_ = resp.Body.Close()

			if got := <-checksum; got != "sum" {
				t.Errorf("trailer X-Checksum received = %q; want %q", got, "sum")
			}
		})
	}
}

func TestTimeoutFilterBoundsEachAttemptBehindARetry(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	_, retry := newRetryHarness(t, 2, 0)

	retryFilter, err := RetryFilter(retry)
	if err != nil {
		t.Fatal(err)
	}

	var (
		mu       sync.Mutex
		contexts []context.Context
	)

	engine := TransportFunc(func(req *http.Request) (*http.Response, error) {
		mu.Lock()
		contexts = append(contexts, req.Context())
		first := len(contexts) == 1
		mu.Unlock()

		if first {
			<-req.Context().Done()

			return nil, req.Context().Err()
		}

		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: req}, nil
	})

	tr := timeoutChain(t, newTimeout(t, clk), engine, retryFilter)

	type result struct {
		resp *http.Response
		err  error
	}

	done := make(chan result, 1)

	go func() {
		resp, err := tr.RoundTrip(newRetryRequest(t, t.Context(), http.MethodGet, nil))
		done <- result{resp, err}
	}()

	waitPending(clk, 1)
	clk.Advance(time.Second)

	r := <-done
	if r.err != nil {
		t.Fatal(r.err)
	}

	defer func() { _ = r.resp.Body.Close() }()

	if len(contexts) != 2 {
		t.Fatalf("attempts = %d; want 2", len(contexts))
	}

	var refusal *resilience.RefusalError
	if !errors.As(context.Cause(contexts[0]), &refusal) {
		t.Errorf("first attempt's cause = %v; want the timeout refusal", context.Cause(contexts[0]))
	}

	if err := contexts[1].Err(); err != nil {
		t.Errorf("second attempt's context ended with %v; want its own deadline still pending", err)
	}

	if clk.Pending() != 1 {
		t.Errorf("pending = %d; want the second attempt's deadline", clk.Pending())
	}
}

// timeoutSet returns a policy set whose timeouts last one second on clk.
func timeoutSet(t *testing.T, clk *clocktest.Manual) *resilience.PolicySet {
	t.Helper()

	set, err := resilience.NewPolicySet(
		resilience.WithSetClock(clk),
		resilience.WithKindDefaults(func(c *resilience.TimeoutConfig) {
			*c = resilience.TimeoutConfig{Duration: time.Second}
		}))
	if err != nil {
		t.Fatal(err)
	}

	return set
}

func TestTimeoutFilterByRefusesANilSetOrNamer(t *testing.T) {
	t.Parallel()

	namer := func(*http.Request) string { return "api" }

	var cfgErr *ConfigError
	if _, err := TimeoutFilterBy(nil, namer); !errors.As(err, &cfgErr) {
		t.Errorf("nil set: err = %v; want a *ConfigError", err)
	}

	if _, err := TimeoutFilterBy(timeoutSet(t, clocktest.New(retryStart())), nil); !errors.As(err, &cfgErr) {
		t.Errorf("nil namer: err = %v; want a *ConfigError", err)
	}
}

func TestTimeoutFilterByBoundsThroughTheNamedPolicy(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	engine := httpclienttest.New(t, httpclienttest.Respond(http.StatusOK, "hello"))

	f, err := TimeoutFilterBy(timeoutSet(t, clk), func(*http.Request) string { return "api" })
	if err != nil {
		t.Fatal(err)
	}

	if f.Name() != "timeout" || f.Order() != OrderTimeout {
		t.Errorf("filter = %q at %d; want %q at %d", f.Name(), f.Order(), "timeout", OrderTimeout)
	}

	tr, err := NewChain(engine, f)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := tr.RoundTrip(newRetryRequest(t, t.Context(), http.MethodGet, nil))
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = resp.Body.Close() }()

	clk.Advance(time.Second)

	var refusal *resilience.RefusalError
	if _, err := io.ReadAll(resp.Body); !errors.As(err, &refusal) || refusal.Policy != "api/timeout" {
		t.Errorf("read err = %v; want the refusal of api/timeout", err)
	}
}

func TestTimeoutFilterByFailsARequestWithAnEmptyName(t *testing.T) {
	t.Parallel()

	engine := httpclienttest.New(t)

	f, err := TimeoutFilterBy(timeoutSet(t, clocktest.New(retryStart())), func(*http.Request) string { return "" })
	if err != nil {
		t.Fatal(err)
	}

	tr, err := NewChain(engine, f)
	if err != nil {
		t.Fatal(err)
	}

	body := &closeTrackedBody{Reader: strings.NewReader("x")}

	resp, err := tr.RoundTrip(newRetryRequest(t, t.Context(), http.MethodPut, body))

	var cfgErr *resilience.ConfigError
	if !errors.As(err, &cfgErr) || resp != nil {
		t.Errorf("RoundTrip = %v, %v; want a *resilience.ConfigError", resp, err)
	}

	if engine.Calls() != 0 || !body.closed.Load() {
		t.Errorf("calls %d, body closed %t; want 0, true", engine.Calls(), body.closed.Load())
	}
}
