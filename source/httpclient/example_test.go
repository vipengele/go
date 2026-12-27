package httpclient_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"time"

	"go.vipengele.org/commons/logging"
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

// WithLogging adds headers and bodies to the record a Client writes for each call. The logger here
// has no redaction rules, so it writes the bodies as given; give it rules that name what is
// sensitive before logging headers or bodies.
func ExampleWithLogging() {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"id":7}`)
	}))
	defer server.Close()

	var records bytes.Buffer

	logger, err := logging.New(logging.Options{Writer: &records, Format: logging.FormatJSON})
	if err != nil {
		fmt.Println(err)

		return
	}

	client, err := httpclient.New(
		httpclient.WithBaseURL(server.URL),
		httpclient.WithLogger(logger),
		httpclient.WithLogging(func(b *httpclient.LogBuilder) { b.RequestBody().ResponseBody() }),
	)
	if err != nil {
		fmt.Println(err)

		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Text closes the response body, which writes the record.
	_, err = client.Post("/widgets").BodyJSON(map[string]string{"name": "sprocket"}).Text(ctx)
	if err != nil {
		fmt.Println(err)

		return
	}

	var record struct {
		Message string `json:"msg"`
		HTTP    struct {
			Status   int             `json:"status"`
			Request  json.RawMessage `json:"request.body"`
			Response json.RawMessage `json:"response.body"`
		} `json:"http"`
	}

	if err := json.Unmarshal(records.Bytes(), &record); err != nil {
		fmt.Println(err)

		return
	}

	fmt.Println(record.Message, record.HTTP.Status)
	fmt.Println(string(record.HTTP.Request))
	fmt.Println(string(record.HTTP.Response))
	// Output:
	// http request 200
	// {"name":"sprocket"}
	// {"id":7}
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

// A classifier decides which answers are retried, here a 403 whose body names a rate limit. A policy
// set option builds its retry Filter without one, so the Filter is added after the option, under the
// same name, and replaces the set's.
func ExampleWithRetryClassifier() {
	var served atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if served.Add(1) == 1 {
			w.WriteHeader(http.StatusForbidden)
			_, _ = fmt.Fprint(w, "rate limit exceeded")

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

	set, err := resilience.NewPolicySet(resilience.WithNameConfig("inventory", func(c *resilience.RetryConfig) {
		c.MaxAttempts = 3
		c.Backoff = backoff
	}))
	if err != nil {
		fmt.Println(err)

		return
	}

	policy, err := resilience.Get[resilience.RetryConfig](set, "inventory")
	if err != nil {
		fmt.Println(err)

		return
	}

	retry, err := httpclient.RetryFilter(policy, httpclient.WithRetryClassifier(
		func(o httpclient.RetryOutcome) (httpclient.RetryDecision, bool) {
			if o.Response == nil || o.Response.StatusCode != http.StatusForbidden {
				return httpclient.DoNotRetry(), false // keep the Filter's rules
			}

			head, err := o.Body(1024)
			if err != nil || !bytes.Contains(head, []byte("rate limit")) {
				return httpclient.DoNotRetry(), false
			}

			return httpclient.RetryWithBackoff(), true
		}))
	if err != nil {
		fmt.Println(err)

		return
	}

	client, err := httpclient.New(
		httpclient.WithBaseURL(server.URL),
		httpclient.WithPolicySet(set, "inventory"),
		httpclient.WithFilter(retry),
	)
	if err != nil {
		fmt.Println(err)

		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	body, err := client.Get("/stock").Text(ctx)
	if err != nil {
		fmt.Println(err)

		return
	}

	fmt.Println(body)
	// Output: in stock
}

// NewEngineWithRedirects follows redirects under the caller's rule. This one returns a redirect to
// /login unfollowed, and leaves every other one to RedirectPolicy.
func ExampleNewEngineWithRedirects() {
	server := httptest.NewServer(http.RedirectHandler("/login", http.StatusFound))
	defer server.Close()

	engine := httpclient.NewEngineWithRedirects(func(req *http.Request, via []*http.Request) error {
		if req.URL.Path == "/login" {
			if req.Body != nil {
				_ = req.Body.Close() // net/http builds a 307 or 308 replay body before the rule and leaves it open
			}

			return http.ErrUseLastResponse
		}

		return httpclient.RedirectPolicy{}.CheckRedirect(req, via)
	})

	client, err := httpclient.New(httpclient.WithBaseURL(server.URL), httpclient.WithEngine(engine))
	if err != nil {
		fmt.Println(err)

		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	resp, err := client.Get("/account").Response(ctx)
	if err != nil {
		fmt.Println(err)

		return
	}
	defer func() { _ = resp.Body.Close() }()

	fmt.Println(resp.StatusCode, resp.Header.Get("Location"))
	// Output: 302 /login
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

// OAuth2 sends each request to the Client's base URL with a bearer token from a TokenSource, here
// ClientCredentials against a token endpoint. The token goes only to the bound origin, which is the
// base URL's unless WithOAuth2BoundOrigin names another.
func ExampleOAuth2() {
	tokenEndpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "s3cret-token",
			"token_type":   "Bearer",
			"expires_in":   3600,
		})
	}))
	defer tokenEndpoint.Close()

	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer s3cret-token" {
			w.WriteHeader(http.StatusUnauthorized)

			return
		}

		_, _ = fmt.Fprint(w, "authorized")
	}))
	defer api.Close()

	source, err := httpclient.ClientCredentials(tokenEndpoint.URL+"/token", "client-id", "client-secret")
	if err != nil {
		fmt.Println(err)

		return
	}

	auth, err := httpclient.OAuth2(source)
	if err != nil {
		fmt.Println(err)

		return
	}

	client, err := httpclient.New(httpclient.WithBaseURL(api.URL), httpclient.WithFilter(auth))
	if err != nil {
		fmt.Println(err)

		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	body, err := client.Get("/me").Text(ctx)
	if err != nil {
		fmt.Println(err)

		return
	}

	fmt.Println(body)
	// Output: authorized
}
