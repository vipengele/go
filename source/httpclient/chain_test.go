package httpclient

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// recorder collects the sequence in which Filters and the engine see a request and its response.
type recorder struct {
	events []string
}

// filter returns a Filter that records "name>" on the way in and "name<" on the way out.
func (r *recorder) filter(name string, order int, opts ...FilterOption) Filter {
	return NewFilter(name, order, func(next Transport) Transport {
		return TransportFunc(func(req *http.Request) (*http.Response, error) {
			r.events = append(r.events, name+">")
			resp, err := next.RoundTrip(req)
			r.events = append(r.events, name+"<")

			return resp, err
		})
	}, opts...)
}

// engine returns a Transport that records "engine" and answers with status.
func (r *recorder) engine(status int) Transport {
	return TransportFunc(func(*http.Request) (*http.Response, error) {
		r.events = append(r.events, "engine")

		return &http.Response{StatusCode: status, Body: http.NoBody}, nil
	})
}

func send(t *testing.T, tr Transport) *http.Response {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://example.test/", nil)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}

	t.Cleanup(func() { _ = resp.Body.Close() })

	return resp
}

func TestOrderBandValues(t *testing.T) {
	cases := []struct {
		name string
		got  int
		want int
	}{
		{"OrderObservability", OrderObservability, 100},
		{"OrderAuth", OrderAuth, 200},
		{"OrderRetry", OrderRetry, 1000},
		{"OrderCircuitBreaker", OrderCircuitBreaker, 1100},
		{"OrderRateLimiter", OrderRateLimiter, 1200},
		{"OrderTimeout", OrderTimeout, 1300},
		{"OrderBulkhead", OrderBulkhead, 1400},
		{"OrderAttempt", OrderAttempt, 2000},
	}

	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("%s = %d, want %d", c.name, c.got, c.want)
		}
	}
}

func TestChainLowerOrderSeesRequestFirstAndResponseLast(t *testing.T) {
	r := &recorder{}

	tr, err := NewChain(r.engine(http.StatusOK),
		r.filter("attempt", OrderAttempt),
		r.filter("observability", OrderObservability),
		r.filter("retry", OrderRetry),
		r.filter("auth", OrderAuth),
	)
	if err != nil {
		t.Fatalf("NewChain: %v", err)
	}

	send(t, tr)

	want := []string{
		"observability>", "auth>", "retry>", "attempt>",
		"engine",
		"attempt<", "retry<", "auth<", "observability<",
	}
	if !slices.Equal(r.events, want) {
		t.Errorf("events = %v, want %v", r.events, want)
	}
}

func TestChainWithNoFiltersBehavesAsTheEngine(t *testing.T) {
	r := &recorder{}
	engine := r.engine(http.StatusTeapot)

	tr, err := NewChain(engine)
	if err != nil {
		t.Fatalf("NewChain: %v", err)
	}

	resp := send(t, tr)

	if resp.StatusCode != http.StatusTeapot {
		t.Errorf("status = %d, want %d", resp.StatusCode, http.StatusTeapot)
	}

	if want := []string{"engine"}; !slices.Equal(r.events, want) {
		t.Errorf("events = %v, want %v", r.events, want)
	}
}

func TestChainFilterSeesTheEngineResponse(t *testing.T) {
	r := &recorder{}

	var seen int

	observe := NewFilter("observe", OrderObservability, func(next Transport) Transport {
		return TransportFunc(func(req *http.Request) (*http.Response, error) {
			resp, err := next.RoundTrip(req)
			if err == nil {
				seen = resp.StatusCode
			}

			return resp, err
		})
	})

	tr, err := NewChain(r.engine(http.StatusAccepted), observe)
	if err != nil {
		t.Fatalf("NewChain: %v", err)
	}

	send(t, tr)

	if seen != http.StatusAccepted {
		t.Errorf("filter saw status %d, want %d", seen, http.StatusAccepted)
	}
}

func TestChainAddReplacesFilterOfTheSameName(t *testing.T) {
	r := &recorder{}

	var c Chain

	c.Add(r.filter("auth", OrderAuth)).
		Add(r.filter("retry", OrderRetry)).
		Add(NewFilter("auth", OrderAttempt, func(next Transport) Transport {
			return TransportFunc(func(req *http.Request) (*http.Response, error) {
				r.events = append(r.events, "auth2>")
				resp, err := next.RoundTrip(req)
				r.events = append(r.events, "auth2<")

				return resp, err
			})
		}))

	tr, err := c.Build(r.engine(http.StatusOK))
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	send(t, tr)

	want := []string{"retry>", "auth2>", "engine", "auth2<", "retry<"}
	if !slices.Equal(r.events, want) {
		t.Errorf("events = %v, want %v", r.events, want)
	}
}

func TestChainRefusesUnsharedDuplicateOrder(t *testing.T) {
	r := &recorder{}

	_, err := NewChain(r.engine(http.StatusOK),
		r.filter("first", OrderRetry),
		r.filter("other", OrderAuth),
		r.filter("second", OrderRetry),
	)

	var de *DuplicateOrderError
	if !errors.As(err, &de) {
		t.Fatalf("err = %v, want a *DuplicateOrderError", err)
	}

	if de.Order != OrderRetry {
		t.Errorf("Order = %d, want %d", de.Order, OrderRetry)
	}

	if want := []string{"first", "second"}; !slices.Equal(de.Names, want) {
		t.Errorf("Names = %v, want %v", de.Names, want)
	}
}

func TestChainReportsTheLowestDuplicateOrder(t *testing.T) {
	r := &recorder{}

	_, err := NewChain(r.engine(http.StatusOK),
		r.filter("t1", OrderTimeout),
		r.filter("a1", OrderAuth),
		r.filter("t2", OrderTimeout),
		r.filter("a2", OrderAuth),
	)

	var de *DuplicateOrderError
	if !errors.As(err, &de) {
		t.Fatalf("err = %v, want a *DuplicateOrderError", err)
	}

	if de.Order != OrderAuth {
		t.Errorf("Order = %d, want %d", de.Order, OrderAuth)
	}
}

func TestChainAcceptsSharedOrderWhenEveryFilterAllowsIt(t *testing.T) {
	r := &recorder{}

	tr, err := NewChain(r.engine(http.StatusOK),
		r.filter("b", OrderAuth, AllowSharedOrder()),
		r.filter("outer", OrderObservability),
		r.filter("a", OrderAuth, AllowSharedOrder()),
		r.filter("c", OrderAuth, AllowSharedOrder()),
	)
	if err != nil {
		t.Fatalf("NewChain: %v", err)
	}

	send(t, tr)

	want := []string{"outer>", "b>", "a>", "c>", "engine", "c<", "a<", "b<", "outer<"}
	if !slices.Equal(r.events, want) {
		t.Errorf("events = %v, want %v", r.events, want)
	}
}

func TestChainRefusesSharedOrderWhenOnlyOneFilterAllowsIt(t *testing.T) {
	r := &recorder{}

	for _, sharedFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("sharedFirst=%t", sharedFirst), func(t *testing.T) {
			first := r.filter("first", OrderAuth)
			second := r.filter("second", OrderAuth, AllowSharedOrder())

			if sharedFirst {
				first = r.filter("first", OrderAuth, AllowSharedOrder())
				second = r.filter("second", OrderAuth)
			}

			_, err := NewChain(r.engine(http.StatusOK), first, second)

			var de *DuplicateOrderError
			if !errors.As(err, &de) {
				t.Fatalf("err = %v, want a *DuplicateOrderError", err)
			}

			if want := []string{"first", "second"}; !slices.Equal(de.Names, want) {
				t.Errorf("Names = %v, want %v", de.Names, want)
			}
		})
	}
}

// plainFilter is a Filter that is not an OrderSharer.
type plainFilter struct {
	name  string
	order int
}

func (f plainFilter) Name() string                  { return f.name }
func (f plainFilter) Order() int                    { return f.order }
func (f plainFilter) Wrap(next Transport) Transport { return next }

func TestChainRefusesSharedOrderWithAFilterThatIsNotAnOrderSharer(t *testing.T) {
	r := &recorder{}

	_, err := NewChain(r.engine(http.StatusOK),
		r.filter("shared", OrderAuth, AllowSharedOrder()),
		plainFilter{name: "plain", order: OrderAuth},
	)

	var de *DuplicateOrderError
	if !errors.As(err, &de) {
		t.Fatalf("err = %v, want a *DuplicateOrderError", err)
	}
}

func TestChainConfigErrors(t *testing.T) {
	r := &recorder{}
	identity := func(next Transport) Transport { return next }

	cases := []struct {
		name    string
		engine  Transport
		filters []Filter
		field   string
	}{
		{"nil engine", nil, nil, "Engine"},
		{"nil filter", r.engine(http.StatusOK), []Filter{nil}, "Filter"},
		{"empty name", r.engine(http.StatusOK), []Filter{NewFilter("", OrderAuth, identity)}, "Filter.Name"},
		{"nil TransportFunc engine", TransportFunc(nil), nil, "Engine"},
		{"nil *Engine engine", (*Engine)(nil), nil, "Engine"},
		{"nil TransportFunc wrap", r.engine(http.StatusOK), []Filter{NewFilter("auth", OrderAuth, func(Transport) Transport { return TransportFunc(nil) })}, "Filter"},
		{"nil *http.Transport engine", (*http.Transport)(nil), nil, "Engine"},
		{"nil *http.Transport wrap", r.engine(http.StatusOK), []Filter{NewFilter("auth", OrderAuth, func(Transport) Transport { return (*http.Transport)(nil) })}, "Filter"},
		{"nil *Engine wrap", r.engine(http.StatusOK), []Filter{NewFilter("auth", OrderAuth, func(Transport) Transport { return (*Engine)(nil) })}, "Filter"},
		{"nil wrap", r.engine(http.StatusOK), []Filter{NewFilter("auth", OrderAuth, nil)}, "Filter"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tr, err := NewChain(c.engine, c.filters...)

			var ce *ConfigError
			if !errors.As(fmt.Errorf("wrapped: %w", err), &ce) {
				t.Fatalf("err = %v, want a *ConfigError", err)
			}

			if ce.Field != c.field {
				t.Errorf("Field = %q, want %q", ce.Field, c.field)
			}

			if tr != nil {
				t.Errorf("Transport = %v, want nil", tr)
			}

			if !strings.HasPrefix(err.Error(), "httpclient: invalid configuration") {
				t.Errorf("Error() = %q", err.Error())
			}
		})
	}
}

func TestChainZeroValueBuildsTheEngine(t *testing.T) {
	r := &recorder{}

	var c Chain

	tr, err := c.Build(r.engine(http.StatusOK))
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	send(t, tr)

	if want := []string{"engine"}; !slices.Equal(r.events, want) {
		t.Errorf("events = %v, want %v", r.events, want)
	}
}
