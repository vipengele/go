package httpclient

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"go.vipengele.org/commons/clock/clocktest"
	"go.vipengele.org/httpclient/httpclienttest"
	"go.vipengele.org/resilience"
)

// newBulkhead returns a bulkhead named "api" of places places and a queue of queue callers, each
// waiting up to an hour, on clk.
func newBulkhead(t *testing.T, clk *clocktest.Manual, places, queue int) *resilience.Bulkhead {
	t.Helper()

	b, err := resilience.NewBulkhead("api",
		resilience.BulkheadConfig{MaxConcurrent: places, MaxQueue: queue, MaxWait: time.Hour},
		resilience.WithClock(clk))
	if err != nil {
		t.Fatal(err)
	}

	return b
}

// bulkheadChain returns engine behind the bulkhead Filter of p.
func bulkheadChain(t *testing.T, p resilience.Policy, engine Transport) Transport {
	t.Helper()

	f, err := BulkheadFilter(p)
	if err != nil {
		t.Fatal(err)
	}

	tr, err := NewChain(engine, f)
	if err != nil {
		t.Fatal(err)
	}

	return tr
}

func TestBulkheadFilterNameAndOrder(t *testing.T) {
	t.Parallel()

	f, err := BulkheadFilter(newBulkhead(t, clocktest.New(retryStart()), 1, 0))
	if err != nil {
		t.Fatal(err)
	}

	if f.Name() != "api/bulkhead" || f.Order() != OrderBulkhead {
		t.Errorf("filter = %q at %d; want %q at %d", f.Name(), f.Order(), "api/bulkhead", OrderBulkhead)
	}
}

func TestBulkheadFilterRefusesANilOrOtherPolicy(t *testing.T) {
	t.Parallel()

	var typedNil *resilience.Bulkhead

	for name, p := range map[string]resilience.Policy{
		"nil":          nil,
		"typed nil":    typedNil,
		"rate limiter": newLimiter(t),
	} {
		var cfgErr *ConfigError
		if _, err := BulkheadFilter(p); !errors.As(err, &cfgErr) {
			t.Errorf("%s: err = %v; want a *ConfigError", name, err)
		}
	}
}

func TestBulkheadFilterHoldsThePlaceUntilTheBodyIsClosed(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	b := newBulkhead(t, clk, 1, 1)
	engine := httpclienttest.New(t,
		httpclienttest.Respond(http.StatusOK, "first"),
		httpclienttest.Respond(http.StatusOK, "second"))
	tr := bulkheadChain(t, b, engine)

	first, err := tr.RoundTrip(newRetryRequest(t, t.Context(), http.MethodGet, nil))
	if err != nil {
		t.Fatal(err)
	}

	if got, _ := io.ReadAll(first.Body); string(got) != "first" || b.Available() != 0 {
		t.Errorf("body %q, available %d; want %q, 0", got, b.Available(), "first")
	}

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

	_ = first.Body.Close()

	second := <-done
	if second.err != nil {
		t.Fatal(second.err)
	}

	if b.Available() != 0 {
		t.Errorf("available = %d while the waiter holds the place; want 0", b.Available())
	}

	_ = second.resp.Body.Close()

	if b.Available() != 1 {
		t.Errorf("available = %d after Close; want 1", b.Available())
	}
}

func TestBulkheadFilterReleasesAtOnceOnAnErrorOrANilResponse(t *testing.T) {
	t.Parallel()

	for name, engine := range map[string]Transport{
		"error":        httpclienttest.New(t, httpclienttest.Fail(errors.New("refused"))),
		"nil response": TransportFunc(func(*http.Request) (*http.Response, error) { return nil, nil }),
	} {
		b := newBulkhead(t, clocktest.New(retryStart()), 1, 0)

		resp, _ := bulkheadChain(t, b, engine).RoundTrip(newRetryRequest(t, t.Context(), http.MethodGet, nil))
		if resp != nil {
			t.Errorf("%s: response = %v; want nil", name, resp)
		}

		if b.Available() != 1 {
			t.Errorf("%s: available = %d; want the place released", name, b.Available())
		}
	}
}

func TestBulkheadFilterReleasesOnceForTwoCloses(t *testing.T) {
	t.Parallel()

	b := newBulkhead(t, clocktest.New(retryStart()), 2, 0)
	engine := httpclienttest.New(t,
		httpclienttest.Respond(http.StatusOK, ""),
		httpclienttest.Respond(http.StatusOK, ""))
	tr := bulkheadChain(t, b, engine)

	first, err := tr.RoundTrip(newRetryRequest(t, t.Context(), http.MethodGet, nil))
	if err != nil {
		t.Fatal(err)
	}

	second, err := tr.RoundTrip(newRetryRequest(t, t.Context(), http.MethodGet, nil))
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = second.Body.Close() }()

	_ = first.Body.Close()
	_ = first.Body.Close()

	if b.Available() != 1 {
		t.Errorf("available = %d; want 1, the second request's place still held", b.Available())
	}
}

func TestBulkheadFilterRefusalClosesTheRequestBody(t *testing.T) {
	t.Parallel()

	b := newBulkhead(t, clocktest.New(retryStart()), 1, 0)
	engine := httpclienttest.New(t, httpclienttest.Respond(http.StatusOK, ""))
	tr := bulkheadChain(t, b, engine)

	held, err := tr.RoundTrip(newRetryRequest(t, t.Context(), http.MethodGet, nil))
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = held.Body.Close() }()

	body := &closeTrackedBody{Reader: strings.NewReader("x")}

	resp, err := tr.RoundTrip(newRetryRequest(t, t.Context(), http.MethodPut, body))

	var refusal *resilience.RefusalError
	if resp != nil || !errors.As(err, &refusal) || refusal.Reason != resilience.ReasonBulkheadFull {
		t.Errorf("RoundTrip = %v, %v; want a nil response and the bulkhead-full refusal", resp, err)
	}

	if engine.Calls() != 1 || !body.closed.Load() {
		t.Errorf("calls %d, body closed %t; want 1, true", engine.Calls(), body.closed.Load())
	}
}

func TestBulkheadFilterKeepsTheWriteSideOfTheBody(t *testing.T) {
	t.Parallel()

	engine := TransportFunc(func(req *http.Request) (*http.Response, error) {
		body := &readWriteBody{Reader: strings.NewReader(""), Writer: io.Discard}

		return &http.Response{StatusCode: http.StatusSwitchingProtocols, Body: body, Request: req}, nil
	})

	resp, err := bulkheadChain(t, newBulkhead(t, clocktest.New(retryStart()), 1, 0), engine).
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

// bulkheadSet returns a policy set whose bulkheads hold one place and queue no caller.
func bulkheadSet(t *testing.T) *resilience.PolicySet {
	t.Helper()

	set, err := resilience.NewPolicySet(
		resilience.WithSetClock(clocktest.New(retryStart())),
		resilience.WithKindDefaults(func(c *resilience.BulkheadConfig) {
			*c = resilience.BulkheadConfig{MaxConcurrent: 1}
		}))
	if err != nil {
		t.Fatal(err)
	}

	return set
}

func TestBulkheadFilterByRefusesANilSetOrNamer(t *testing.T) {
	t.Parallel()

	namer := func(*http.Request) string { return "api" }

	var cfgErr *ConfigError
	if _, err := BulkheadFilterBy(nil, namer); !errors.As(err, &cfgErr) {
		t.Errorf("nil set: err = %v; want a *ConfigError", err)
	}

	if _, err := BulkheadFilterBy(bulkheadSet(t), nil); !errors.As(err, &cfgErr) {
		t.Errorf("nil namer: err = %v; want a *ConfigError", err)
	}
}

func TestBulkheadFilterByLimitsThroughTheNamedPolicy(t *testing.T) {
	t.Parallel()

	engine := httpclienttest.New(t, httpclienttest.Respond(http.StatusOK, ""))

	f, err := BulkheadFilterBy(bulkheadSet(t), func(*http.Request) string { return "api" })
	if err != nil {
		t.Fatal(err)
	}

	if f.Name() != "bulkhead" || f.Order() != OrderBulkhead {
		t.Errorf("filter = %q at %d; want %q at %d", f.Name(), f.Order(), "bulkhead", OrderBulkhead)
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

	var refusal *resilience.RefusalError
	if _, err := tr.RoundTrip(newRetryRequest(t, t.Context(), http.MethodGet, nil)); !errors.As(err, &refusal) {
		t.Errorf("second call: err = %v; want a refusal", err)
	}
}

func TestBulkheadFilterByFailsARequestWithAnEmptyName(t *testing.T) {
	t.Parallel()

	engine := httpclienttest.New(t)

	f, err := BulkheadFilterBy(bulkheadSet(t), func(*http.Request) string { return "" })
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
