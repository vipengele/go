package httpclient_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"time"

	"go.vipengele.org/httpclient"
	"go.vipengele.org/resilience"
)

func Example() {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"method":%q,"path":%q}`, r.Method, r.URL.Path)
	}))
	defer server.Close()

	client, err := httpclient.New(httpclient.WithBaseURL(server.URL + "/api"))
	if err != nil {
		fmt.Println(err)

		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var out struct {
		Method string `json:"method"`
		Path   string `json:"path"`
	}

	err = client.Post("/widgets").
		BodyJSON(map[string]string{"name": "sprocket"}).
		JSON(ctx, &out)
	if err != nil {
		fmt.Println(err)

		return
	}

	fmt.Println(out.Method, out.Path)
	// Output: POST /api/widgets
}

// WithPolicySet adds a Filter for each policy kind a resilience.PolicySet holds under one name, here
// a retry and a timeout for "inventory". A GET that fails with a 503 is sent again.
func ExampleWithPolicySet() {
	var served atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if served.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)

			return
		}

		_, _ = fmt.Fprint(w, "in stock")
	}))
	defer server.Close()

	backoff, err := resilience.FixedBackoff(time.Millisecond)
	if err != nil {
		fmt.Println(err)

		return
	}

	set, err := resilience.NewPolicySet(
		resilience.WithNameConfig("inventory", func(c *resilience.RetryConfig) {
			c.MaxAttempts = 3
			c.Backoff = backoff
		}),
		resilience.WithNameConfig("inventory", func(c *resilience.TimeoutConfig) { c.Duration = 2 * time.Second }),
	)
	if err != nil {
		fmt.Println(err)

		return
	}

	client, err := httpclient.New(
		httpclient.WithBaseURL(server.URL),
		httpclient.WithPolicySet(set, "inventory"),
	)
	if err != nil {
		fmt.Println(err)

		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var attrs *httpclient.Attributes

	body, err := client.Get("/stock").
		Attr(func(a *httpclient.Attributes) { attrs = a }).
		Text(ctx)
	if err != nil {
		fmt.Println(err)

		return
	}

	attempts, _ := httpclient.Attempts(attrs)
	fmt.Println(body, attempts)
	// Output: in stock 2
}

// WithPolicySetBy resolves the policies per request, here by host, so each host has its own
// circuit breaker. The base URL bounds the hosts, so the namer names a bounded set of values; the
// host is lower-cased and loses its port so one host has one name.
func ExampleWithPolicySetBy() {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, "ok")
	}))
	defer server.Close()

	set, err := resilience.NewPolicySet()
	if err != nil {
		fmt.Println(err)

		return
	}

	client, err := httpclient.New(
		httpclient.WithBaseURL(server.URL),
		httpclient.WithPolicySetBy(set,
			func(req *http.Request) string { return strings.ToLower(req.URL.Hostname()) },
			resilience.KindCircuitBreaker,
		),
	)
	if err != nil {
		fmt.Println(err)

		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var attrs *httpclient.Attributes

	_, err = client.Get("/").
		Attr(func(a *httpclient.Attributes) { attrs = a }).
		Text(ctx)
	if err != nil {
		fmt.Println(err)

		return
	}

	state, _ := httpclient.CircuitState(attrs)
	fmt.Println(state)
	// Output: closed
}
