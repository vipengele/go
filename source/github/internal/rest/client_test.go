package rest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.vipengele.org/commons/clock/clocktest"
	"go.vipengele.org/commons/logging"
	"go.vipengele.org/httpclient"
	"go.vipengele.org/resilience"
)

const testToken = "ghp_testtoken"

func testStart() time.Time { return time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC) }

// A sleepClock is a manual clock on which every sleep ends at once, moving the clock by its length.
type sleepClock struct {
	*clocktest.Manual

	mu     sync.Mutex
	sleeps []time.Duration
}

func newSleepClock() *sleepClock { return &sleepClock{Manual: clocktest.New(testStart())} }

func (c *sleepClock) Sleep(ctx context.Context, d time.Duration) error {
	c.mu.Lock()
	c.sleeps = append(c.sleeps, d)
	c.mu.Unlock()
	c.Advance(d)

	return ctx.Err()
}

func (c *sleepClock) slept() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()

	return slices.Clone(c.sleeps)
}

// A received is a request as the server got it.
type received struct {
	method, uri, body string
	header            http.Header
}

// A server answers the n-th request with the n-th handler, and further ones with the last.
type server struct {
	*httptest.Server

	mu       sync.Mutex
	requests []received
}

func newServer(t *testing.T, answers ...http.HandlerFunc) *server {
	t.Helper()

	s := &server{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)

		s.mu.Lock()
		s.requests = append(s.requests, received{r.Method, r.URL.RequestURI(), string(body), r.Header.Clone()})
		answer := answers[min(len(s.requests), len(answers))-1]
		s.mu.Unlock()

		answer(w, r)
	}))
	t.Cleanup(s.Close)

	return s
}

func (s *server) received() []received {
	s.mu.Lock()
	defer s.mu.Unlock()

	return slices.Clone(s.requests)
}

// answer responds with status and body, and the headers given as name, value pairs.
func answer(status int, body string, headers ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		for i := 0; i < len(headers); i += 2 {
			w.Header().Set(headers[i], headers[i+1])
		}

		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

// loseConnection closes the connection without an answer.
func loseConnection(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }

// loseBody closes the connection in the middle of the body of a 200.
func loseBody(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Length", "100")
	_, _ = io.WriteString(w, "{")

	panic(http.ErrAbortHandler)
}

func tokenFilter() httpclient.Filter {
	return httpclient.NewFilter("token", httpclient.OrderAuth, func(next httpclient.Transport) httpclient.Transport {
		return httpclient.TransportFunc(func(req *http.Request) (*http.Response, error) {
			req = req.Clone(req.Context())
			req.Header.Set("Authorization", "Bearer "+testToken)

			return next.RoundTrip(req)
		})
	})
}

func newClient(t *testing.T, apiURL string, opts ...Option) *Client {
	t.Helper()

	c, err := New("test-agent", tokenFilter(),
		append([]Option{WithAPIURL(apiURL), WithLogger(logging.Discard())}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}

	return c
}

func TestHeadersAndURL(t *testing.T) {
	s := newServer(t, answer(200, `{"ok":true}`, "Link", "next"))
	c := newClient(t, s.URL+"/api/v3")

	resp, err := c.Write(t.Context(), Request{
		Method: http.MethodPost,
		Path:   "/repos/o/r?a=1",
		Query:  url.Values{"b": {"2"}},
		Header: http.Header{"X-Extra": {"yes"}},
		Body:   map[string]int{"n": 1},
	})
	if err != nil {
		t.Fatal(err)
	}

	if resp.StatusCode != 200 || string(resp.Body) != `{"ok":true}` || resp.Header.Get("Link") != "next" {
		t.Errorf("response = %+v", resp)
	}

	got := s.received()[0]
	if got.method != http.MethodPost || got.uri != "/api/v3/repos/o/r?a=1&b=2" || got.body != `{"n":1}` {
		t.Errorf("request = %+v", got)
	}

	for name, want := range map[string]string{
		"User-Agent":           "test-agent",
		"Accept":               "application/vnd.github+json",
		"X-GitHub-Api-Version": "2022-11-28",
		"Authorization":        "Bearer " + testToken,
		"X-Extra":              "yes",
	} {
		if got.header.Get(name) != want {
			t.Errorf("%s = %q, want %q", name, got.header.Get(name), want)
		}
	}
}

func TestHeaderNameInAnyCaseSendsEveryValue(t *testing.T) {
	s := newServer(t, answer(200, `{}`))
	c := newClient(t, s.URL)

	_, err := c.Read(t.Context(), Request{
		Method: http.MethodGet,
		Path:   "/user",
		Header: http.Header{"if-none-match": {`"b"`, `"c"`}, "If-None-Match": {`"a"`}},
	})
	if err != nil {
		t.Fatal(err)
	}

	if got, want := s.received()[0].header.Values("If-None-Match"), []string{`"a", "b", "c"`}; !slices.Equal(got, want) {
		t.Errorf("If-None-Match = %q, want %q", got, want)
	}
}

func TestNewRefuses(t *testing.T) {
	for name, tt := range map[string]struct {
		userAgent string
		opts      []Option
	}{
		"an empty user agent":   {"", nil},
		"a relative API URL":    {"a", []Option{WithAPIURL("api.github.com")}},
		"an API URL of slashes": {"a", []Option{WithAPIURL("//")}},
		"no response bytes":     {"a", []Option{WithMaxResponseBytes(0)}},
		"a timeout of nothing":  {"a", []Option{WithTimeout(0)}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := New(tt.userAgent, nil, tt.opts...); err == nil {
				t.Error("New returned no error")
			}
		})
	}
}

func TestACredentialIsRefusedOverHTTPBeyondTheLocalMachine(t *testing.T) {
	for apiURL, refused := range map[string]bool{
		"http://github.example.com/api/v3": true,
		"HTTP://github.example.com":        true,
		"http://localhost.example.com":     true,
		"http://10.0.0.1:8080":             true,
		"http://0.0.0.0":                   true,
		"http://[2001:db8::1]":             true,
		"https://github.example.com":       false,
		"http://localhost:8080":            false,
		"http://LOCALHOST":                 false,
		"http://127.0.0.2:8080/api/v3":     false,
		"http://[::1]:8080":                false,
		"http://[::ffff:127.0.0.1]":        false,
	} {
		_, err := New("tool", tokenFilter(), WithAPIURL(apiURL))

		if _, isConfig := errors.AsType[*httpclient.ConfigError](err); isConfig != refused || (err != nil) != refused {
			t.Errorf("%s: err = %v, want a *httpclient.ConfigError: %t", apiURL, err, refused)
		}

		if _, err := New("tool", nil, WithAPIURL(apiURL)); err != nil {
			t.Errorf("%s without a credential: err = %v", apiURL, err)
		}
	}
}

func TestResend(t *testing.T) {
	const half, full = 500 * time.Millisecond, time.Second

	limited := answer(429, `{}`, "Retry-After", "7")
	ok := answer(200, `{}`)

	tests := map[string]struct {
		method  string
		reads   bool
		answers []http.HandlerFunc
		sleeps  []time.Duration
		// status is that of the *StatusError expected, 0 for a success and -1 for another error.
		status int
	}{
		"GET read after a 502":              {"GET", true, []http.HandlerFunc{answer(502, ""), ok}, []time.Duration{half}, 0},
		"POST read after a 502":             {"POST", true, []http.HandlerFunc{answer(502, ""), ok}, []time.Duration{half}, 0},
		"read after a 408":                  {"GET", true, []http.HandlerFunc{answer(408, ""), ok}, []time.Duration{half}, 0},
		"read after a lost connection":      {"POST", true, []http.HandlerFunc{loseConnection, ok}, []time.Duration{half}, 0},
		"read after a lost body":            {"POST", true, []http.HandlerFunc{loseBody, ok}, []time.Duration{half}, 0},
		"read whose body stays lost":        {"POST", true, []http.HandlerFunc{loseBody}, []time.Duration{half, full}, -1},
		"read of a 502 that stays":          {"GET", true, []http.HandlerFunc{answer(503, ""), answer(500, ""), answer(502, "")}, []time.Duration{half, full}, 502},
		"read of a 503 naming a time":       {"GET", true, []http.HandlerFunc{answer(503, "", "Retry-After", "9"), ok}, []time.Duration{9 * time.Second}, 0},
		"read of a 503 past the ceiling":    {"GET", true, []http.HandlerFunc{answer(503, "", "Retry-After", "61")}, nil, 503},
		"read of a 503 waits count":         {"GET", true, []http.HandlerFunc{answer(503, "", "Retry-After", "40"), answer(503, "", "Retry-After", "21")}, []time.Duration{40 * time.Second}, 503},
		"read of a 404":                     {"GET", true, []http.HandlerFunc{answer(404, "")}, nil, 404},
		"PUT write after a 502":             {"PUT", false, []http.HandlerFunc{answer(502, "")}, nil, 502},
		"DELETE write after a 502":          {"DELETE", false, []http.HandlerFunc{answer(502, "")}, nil, 502},
		"write after a 503 naming a time":   {"PUT", false, []http.HandlerFunc{answer(503, "", "Retry-After", "1")}, nil, 503},
		"write after a 503 of a spent rate": {"PUT", false, []http.HandlerFunc{answer(503, "secondary rate limit", "X-RateLimit-Remaining", "0")}, nil, 503},
		"write after a 408":                 {"DELETE", false, []http.HandlerFunc{answer(408, "")}, nil, 408},
		"write after a lost connection":     {"DELETE", false, []http.HandlerFunc{loseConnection}, nil, -1},
		"write after a lost body":           {"DELETE", false, []http.HandlerFunc{loseBody}, nil, -1},
		"write after a rate limit":          {"POST", false, []http.HandlerFunc{limited, ok}, []time.Duration{7 * time.Second}, 0},
		"write after a rate limit then 502": {"POST", false, []http.HandlerFunc{limited, answer(502, "")}, []time.Duration{7 * time.Second}, 502},
		"read after a rate limit":           {"GET", true, []http.HandlerFunc{limited, ok}, []time.Duration{7 * time.Second}, 0},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			s := newServer(t, tt.answers...)
			s.Config.ErrorLog = slog.NewLogLogger(slog.DiscardHandler, slog.LevelError)
			clk := newSleepClock()
			c := newClient(t, s.URL, WithClock(clk))

			request := Request{Method: tt.method, Path: "/x"}
			if tt.method == "POST" {
				request.Body = "payload"
			}

			call := c.Write
			if tt.reads {
				call = c.Read
			}

			_, err := call(t.Context(), request)

			var status *StatusError

			switch {
			case tt.status == 0:
				if err != nil {
					t.Errorf("err = %v", err)
				}
			case tt.status < 0:
				if err == nil || errors.As(err, &status) {
					t.Errorf("err = %v, want one without a status", err)
				}
			case !errors.As(err, &status) || status.StatusCode != tt.status:
				t.Errorf("err = %v, want status %d", err, tt.status)
			}

			if got := clk.slept(); !slices.Equal(got, tt.sleeps) {
				t.Errorf("slept %v, want %v", got, tt.sleeps)
			}

			requests := s.received()
			if len(requests) != len(tt.sleeps)+1 {
				t.Errorf("server got %d requests, want %d", len(requests), len(tt.sleeps)+1)
			}

			for _, r := range requests {
				if tt.method == "POST" && r.body != `"payload"` {
					t.Errorf("body = %q", r.body)
				}
			}
		})
	}
}

// bodyReadSignal is a Transport that sends to it when a body is first read. The headers have then
// passed through every Filter.
type bodyReadSignal chan struct{}

func (s bodyReadSignal) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := http.DefaultTransport.RoundTrip(r)
	if err == nil {
		resp.Body = &signalBody{ReadCloser: resp.Body, signal: s}
	}

	return resp, err
}

type signalBody struct {
	io.ReadCloser
	signal bodyReadSignal
	once   sync.Once
}

func (b *signalBody) Read(p []byte) (int, error) {
	b.once.Do(func() {
		select {
		case b.signal <- struct{}{}:
		default:
		}
	})

	return b.ReadCloser.Read(p)
}

func TestTimeoutBoundsHeadersAndBody(t *testing.T) {
	stallHeaders := func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }
	stallBody := func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "{")
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
	}

	for name, tt := range map[string]struct {
		stall http.HandlerFunc
		body  bool
		reads bool
		want  int
	}{
		"headers of a read":  {stallHeaders, false, true, 2},
		"body of a read":     {stallBody, true, true, 2},
		"headers of a write": {stallHeaders, false, false, 1},
		"body of a write":    {stallBody, true, false, 1},
	} {
		t.Run(name, func(t *testing.T) {
			s := newServer(t, tt.stall, answer(200, `{}`))
			clk := newSleepClock()
			reading := make(bodyReadSignal, 1)
			c := newClient(t, s.URL, WithClock(clk), WithTimeout(time.Minute),
				WithHTTPClient(&http.Client{Transport: reading}))

			// The bound of the system clock turns an attempt that never ends into a failure.
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()

			call := c.Write
			if tt.reads {
				call = c.Read
			}

			done := make(chan error, 1)

			go func() {
				_, err := call(ctx, Request{Method: "PUT", Path: "/x"})
				done <- err
			}()

			for len(s.received()) < 1 {
				runtime.Gosched()
			}

			if tt.body {
				select {
				case <-reading:
				case <-ctx.Done():
					t.Fatal("the body was never read")
				}
			}

			clk.Advance(time.Minute)

			err := <-done

			var refusal *resilience.RefusalError
			if tt.reads && err != nil || !tt.reads && !errors.As(err, &refusal) {
				t.Errorf("err = %v", err)
			}

			if got := len(s.received()); got != tt.want {
				t.Errorf("server got %d requests, want %d", got, tt.want)
			}
		})
	}
}

// readCounter is a Transport that counts the bytes read of the bodies it answers with.
type readCounter struct{ n int }

func (c *readCounter) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := http.DefaultTransport.RoundTrip(r)
	if err == nil {
		resp.Body = &countedBody{ReadCloser: resp.Body, counter: c}
	}

	return resp, err
}

type countedBody struct {
	io.ReadCloser
	counter *readCounter
}

func (b *countedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.counter.n += n

	return n, err
}

func TestARequestCapBelowTheClientCapBoundsWhatIsRead(t *testing.T) {
	s := newServer(t, answer(200, "0123456789"))
	counter := &readCounter{}
	c := newClient(t, s.URL, WithMaxResponseBytes(100), WithHTTPClient(&http.Client{Transport: counter}))

	_, err := c.Read(t.Context(), Request{Method: http.MethodGet, Path: "/x", MaxResponseBytes: 4})

	var large *httpclient.ResponseTooLargeError
	if !errors.As(err, &large) || large.Limit != 4 {
		t.Errorf("err = %v, want a *ResponseTooLargeError of 4 bytes", err)
	}

	if counter.n != 5 {
		t.Errorf("%d bytes of the body were read, want 5", counter.n)
	}
}

func TestMaxResponseBytes(t *testing.T) {
	const body = "0123456789"

	for _, reads := range []bool{true, false} {
		t.Run(fmt.Sprintf("reads=%t", reads), func(t *testing.T) {
			s := newServer(t, answer(200, body))

			for limit, tooLarge := range map[int64]bool{9: true, 10: false} {
				c := newClient(t, s.URL, WithMaxResponseBytes(limit))

				call := c.Write
				if reads {
					call = c.Read
				}

				_, err := call(t.Context(), Request{Method: "GET", Path: "/x"})

				var large *httpclient.ResponseTooLargeError
				if errors.As(err, &large) != tooLarge || !tooLarge && err != nil {
					t.Errorf("cap %d: err = %v", limit, err)
				}
			}

			if got := len(s.received()); got != 2 {
				t.Errorf("server got %d requests, want 2", got)
			}
		})
	}

	t.Run("an error body keeps its own cap", func(t *testing.T) {
		s := newServer(t, answer(422, `{"message":"longer than the cap"}`))
		c := newClient(t, s.URL, WithMaxResponseBytes(1))

		_, err := c.Read(t.Context(), Request{Method: "GET", Path: "/x"})

		var status *StatusError
		if !errors.As(err, &status) || status.Message != "longer than the cap" {
			t.Errorf("err = %v", err)
		}
	})
}

func TestNotModified(t *testing.T) {
	s := newServer(t, answer(304, ""))
	c := newClient(t, s.URL)

	resp, err := c.Read(t.Context(), Request{Method: "GET", Path: "/x", HandlesNotModified: true})
	if err != nil || resp.StatusCode != 304 {
		t.Errorf("handled: %v, %v", resp, err)
	}

	var status *StatusError
	if _, err = c.Read(t.Context(), Request{Method: "GET", Path: "/x"}); !errors.As(err, &status) || status.StatusCode != 304 {
		t.Errorf("not handled: err = %v", err)
	}
}

func TestNoTokenInErrorsOrLogs(t *testing.T) {
	var log bytes.Buffer

	logger, err := logging.New(logging.Options{Writer: &log})
	if err != nil {
		t.Fatal(err)
	}

	for name, handler := range map[string]http.HandlerFunc{
		"status":          answer(500, `{}`),
		"rate limit":      answer(429, `{}`),
		"rejected":        answer(401, `{}`),
		"lost connection": loseConnection,
		"redirect":        answer(302, "", "Location", "https://user:"+testToken+"@codeload.example/x?token="+testToken+"#"+testToken),
	} {
		t.Run(name, func(t *testing.T) {
			s := newServer(t, handler)
			s.Config.ErrorLog = slog.NewLogLogger(slog.DiscardHandler, slog.LevelError)
			c := newClient(t, s.URL, WithLogger(logger), WithRateLimitCeiling(0))

			_, err := c.Write(t.Context(), Request{Method: "DELETE", Path: "/x"})
			if err == nil {
				t.Fatal("no error")
			}

			if text := fmt.Sprintf("%v %+v", err, err); strings.Contains(text, testToken) {
				t.Errorf("the error holds the token: %s", text)
			}
		})
	}

	if strings.Count(log.String(), "http request") != 5 || strings.Contains(log.String(), testToken) {
		t.Errorf("records = %s", log.String())
	}
}

func TestErrorsNameThePathBelowTheAPIURL(t *testing.T) {
	s := newServer(t, answer(404, ""))
	c := newClient(t, s.URL+"/api/v3")
	otherCase := strings.Replace(s.URL, "http://", "HTTP://", 1)

	for path, want := range map[string]string{
		"/repos/o/r?q=1":                       "/repos/o/r",
		s.URL + "/api/v3/repos/o/r?page=2":     "/repos/o/r",
		otherCase + "/api/v3/repos/o/r?page=2": "/repos/o/r",
		s.URL + "/api/graphql":                 "/api/graphql",
	} {
		_, err := c.Read(t.Context(), Request{Method: "GET", Path: path})

		var status *StatusError
		if !errors.As(err, &status) || status.Path != want {
			t.Errorf("%s: err = %v, want the path %s", path, err, want)
		}
	}
}

func TestAPIURLIsTheOneRequestPathsAreAppendedTo(t *testing.T) {
	for _, tc := range []struct {
		opts []Option
		want string
	}{
		{nil, "https://api.github.com"},
		{[]Option{WithAPIURL("")}, "https://api.github.com"},
		{[]Option{WithAPIURL("https://github.example.com/api/v3/")}, "https://github.example.com/api/v3"},
	} {
		if got := APIURL(tc.opts...); got != tc.want {
			t.Errorf("APIURL() = %q, want %q", got, tc.want)
		}
	}
}
