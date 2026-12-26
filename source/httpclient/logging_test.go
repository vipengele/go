package httpclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"go.vipengele.org/commons/clock/clocktest"
	"go.vipengele.org/commons/execctx"
	"go.vipengele.org/commons/logging"
	"go.vipengele.org/commons/logging/logtest"
	"go.vipengele.org/httpclient/httpclienttest"
	"go.vipengele.org/resilience"
)

const logBase = "https://api.test"

// recordingLogger returns a Logger and the Recorder of what it writes.
func recordingLogger() (*logging.Logger, *logtest.Recorder) {
	rec := logtest.New()
	logger := logging.Discard()
	logger.AddDownstream(rec)

	return logger, rec
}

// loggedClient returns a Client on logBase over engine and the Recorder of its records.
func loggedClient(t *testing.T, engine Transport, filters ...Filter) (*Client, *logtest.Recorder) {
	t.Helper()

	logger, rec := recordingLogger()
	opts := []Option{WithBaseURL(logBase), WithEngine(engine), WithLogger(logger)}

	for _, f := range filters {
		opts = append(opts, WithFilter(f))
	}

	c, err := New(opts...)
	if err != nil {
		t.Fatal(err)
	}

	return c, rec
}

// onlyRecord returns the one record rec holds.
func onlyRecord(t *testing.T, rec *logtest.Recorder) logtest.Record {
	t.Helper()

	records := rec.Records()
	if len(records) != 1 {
		t.Fatalf("records = %+v, want one", records)
	}

	return records[0]
}

// must returns the function that unwraps what a Filter constructor returned.
func must(t *testing.T) func(Filter, error) Filter {
	t.Helper()

	return func(f Filter, err error) Filter {
		t.Helper()

		if err != nil {
			t.Fatal(err)
		}

		return f
	}
}

func retryOf(t *testing.T, attempts int) Filter {
	t.Helper()

	_, p := newRetryHarness(t, attempts, 0)

	return must(t)(RetryFilter(p))
}

// authOf returns an auth Filter whose n-th token request fails with errs[n-1] when that is set.
func authOf(t *testing.T, errs ...error) Filter {
	t.Helper()

	clk := clocktest.New(retryStart())

	return must(t)(OAuth2(&fakeSource{clock: clk, errs: errs}, WithOAuth2Clock(clk)))
}

func TestCallRecordOutcome(t *testing.T) {
	t.Parallel()

	respond := httpclienttest.Respond
	broken := errors.New("connection reset")

	openAfterOne := breakerConfig()
	openAfterOne.WindowCalls, openAfterOne.MinCalls = 1, 1

	for name, tc := range map[string]struct {
		filters func(*testing.T) []Filter
		steps   []httpclienttest.Step
		level   slog.Level
		message string
		sends   int64
		// status is the status the record carries, 0 for none.
		status int64
		failed bool
	}{
		"success": {
			steps: []httpclienttest.Step{respond(204, "")},
			level: slog.LevelInfo, message: "http request", sends: 1, status: 204,
		},
		"4xx": {
			steps: []httpclienttest.Step{respond(404, "")},
			level: slog.LevelInfo, message: "http request", sends: 1, status: 404,
		},
		"5xx": {
			steps: []httpclienttest.Step{respond(500, "")},
			level: slog.LevelError, message: "http request", sends: 1, status: 500,
		},
		"transport error": {
			steps: []httpclienttest.Step{httpclienttest.Fail(broken)},
			level: slog.LevelWarn, message: "http request", sends: 1, failed: true,
		},
		"retried to success": {
			filters: func(t *testing.T) []Filter { return []Filter{retryOf(t, 3)} },
			steps:   []httpclienttest.Step{respond(503, ""), httpclienttest.Fail(broken), respond(200, "")},
			level:   slog.LevelInfo, message: "http request", sends: 3, status: 200,
		},
		"retried to 5xx": {
			filters: func(t *testing.T) []Filter { return []Filter{retryOf(t, 2)} },
			steps:   []httpclienttest.Step{respond(503, ""), respond(502, "")},
			level:   slog.LevelError, message: "http request", sends: 2, status: 502,
		},
		"5xx then transport error": {
			filters: func(t *testing.T) []Filter { return []Filter{retryOf(t, 2)} },
			steps:   []httpclienttest.Step{respond(503, ""), httpclienttest.Fail(broken)},
			level:   slog.LevelWarn, message: "http request", sends: 2, failed: true,
		},
		"breaker opens after a 5xx": {
			filters: func(t *testing.T) []Filter {
				return []Filter{retryOf(t, 3), must(t)(CircuitBreakerFilter(newBreaker(t, openAfterOne)))}
			},
			steps: []httpclienttest.Step{respond(503, "")},
			level: slog.LevelError, message: "http request", sends: 1, status: 503, failed: true,
		},
		"breaker opens after a transport error": {
			filters: func(t *testing.T) []Filter {
				return []Filter{retryOf(t, 3), must(t)(CircuitBreakerFilter(newBreaker(t, openAfterOne)))}
			},
			steps: []httpclienttest.Step{httpclienttest.Fail(broken)},
			level: slog.LevelWarn, message: "http request", sends: 1, failed: true,
		},
		"refused before any send": {
			filters: func(t *testing.T) []Filter {
				b := newBulkhead(t, clocktest.New(retryStart()), 1, 0)
				if _, err := b.Acquire(t.Context()); err != nil {
					t.Fatal(err)
				}

				return []Filter{must(t)(BulkheadFilter(b))}
			},
			level: slog.LevelWarn, message: "http request not sent", failed: true,
		},
		"replayed after a 401": {
			filters: func(t *testing.T) []Filter { return []Filter{authOf(t)} },
			steps:   []httpclienttest.Step{respond(401, ""), respond(200, "")},
			level:   slog.LevelInfo, message: "http request", sends: 2, status: 200,
		},
		"token refused": {
			filters: func(t *testing.T) []Filter { return []Filter{authOf(t, &TokenRefusedError{StatusCode: 401})} },
			level:   slog.LevelError, message: "http request not sent", failed: true,
		},
		"token refused after a 401": {
			filters: func(t *testing.T) []Filter { return []Filter{authOf(t, nil, &TokenRefusedError{StatusCode: 400})} },
			steps:   []httpclienttest.Step{respond(401, "")},
			level:   slog.LevelError, message: "http request", sends: 1, failed: true,
		},
		"token endpoint 5xx": {
			filters: func(t *testing.T) []Filter {
				return []Filter{authOf(t, &TokenEndpointError{StatusCode: 503, Err: broken})}
			},
			level: slog.LevelError, message: "http request not sent", failed: true,
		},
		"token endpoint unreachable": {
			filters: func(t *testing.T) []Filter { return []Filter{authOf(t, &TokenEndpointError{Err: broken})} },
			level:   slog.LevelWarn, message: "http request not sent", failed: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var filters []Filter
			if tc.filters != nil {
				filters = tc.filters(t)
			}

			c, rec := loggedClient(t, httpclienttest.New(t, tc.steps...), filters...)

			resp, err := c.Get("/items").Response(t.Context())
			if (err != nil) != tc.failed {
				t.Fatalf("err = %v, want failed = %v", err, tc.failed)
			}

			if err == nil {
				_ = resp.Body.Close()
			}

			got := onlyRecord(t, rec)
			if got.Level != tc.level || got.Message != tc.message {
				t.Errorf("record = %v %q, want %v %q", got.Level, got.Message, tc.level, tc.message)
			}

			if got.Attrs["http.sends"] != tc.sends {
				t.Errorf("http.sends = %v, want %d", got.Attrs["http.sends"], tc.sends)
			}

			if status, _ := got.Attrs["http.status"].(int64); status != tc.status {
				t.Errorf("http.status = %v, want %d", got.Attrs["http.status"], tc.status)
			}

			if logged, _ := got.Attrs["err"].(error); !errors.Is(logged, err) {
				t.Errorf("err = %v, want %v", got.Attrs["err"], err)
			}
		})
	}
}

func TestCallRecordOfAnEndedContext(t *testing.T) {
	t.Parallel()

	expired, stop := context.WithDeadline(t.Context(), time.Unix(0, 0))
	defer stop()

	cancelled, cancel := context.WithCancel(t.Context())
	cancel()

	midway, cancelMidway := context.WithCancel(t.Context())
	defer cancelMidway()

	cancelling := TransportFunc(func(req *http.Request) (*http.Response, error) {
		cancelMidway()

		return nil, req.Context().Err()
	})

	for name, tc := range map[string]struct {
		ctx     context.Context
		engine  Transport
		level   slog.Level
		message string
	}{
		"cancelled before the send": {cancelled, httpclienttest.New(t), slog.LevelInfo, "http request not sent"},
		"cancelled during the send": {midway, cancelling, slog.LevelInfo, "http request"},
		"deadline passed":           {expired, httpclienttest.New(t), slog.LevelWarn, "http request not sent"},
	} {
		// Not parallel: the contexts end with the parent test.
		t.Run(name, func(t *testing.T) {
			c, rec := loggedClient(t, tc.engine)

			if err := c.Get("/").Do(tc.ctx); err == nil {
				t.Fatal("err = nil")
			}

			if got := onlyRecord(t, rec); got.Level != tc.level || got.Message != tc.message {
				t.Errorf("record = %v %q, want %v %q", got.Level, got.Message, tc.level, tc.message)
			}
		})
	}
}

func TestCallRecordAttributes(t *testing.T) {
	t.Parallel()

	engine := httpclienttest.New(t, httpclienttest.Respond(200, "", httpclienttest.Header("X-Request-Id", "down-1")))
	c, rec := loggedClient(t, engine)

	ctx, done := execctx.NewUnitOfWork(t.Context())
	defer done()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://other.test:8080/a%2Fb?page=2", nil)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := c.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	got := onlyRecord(t, rec)
	for key, want := range map[string]any{
		"http.method":           "POST",
		"http.host":             "other.test:8080",
		"http.path":             "/a%2Fb",
		"http.query":            "page=2",
		"http.status":           int64(200),
		"http.sends":            int64(1),
		"downstream_request_id": "down-1",
		"correlation_id":        execctx.CorrelationID(ctx),
	} {
		if got.Attrs[key] != want {
			t.Errorf("%s = %v, want %v", key, got.Attrs[key], want)
		}
	}

	if _, ok := got.Attrs["http.elapsed"].(time.Duration); !ok {
		t.Errorf("http.elapsed = %v, want a time.Duration", got.Attrs["http.elapsed"])
	}
}

// The record is written outside a Filter of the lowest order, so it holds the status that Filter
// returns, and the probe sits inside one of the highest, so it counts each time that Filter sends.
func TestCallRecordSurroundsEveryFilter(t *testing.T) {
	t.Parallel()

	twice := NewFilter("twice", 1<<30, func(next Transport) Transport {
		return TransportFunc(func(req *http.Request) (*http.Response, error) {
			first, err := next.RoundTrip(req.Clone(req.Context()))
			if err != nil {
				return nil, err
			}

			_ = first.Body.Close()

			return next.RoundTrip(req)
		})
	})
	teapot := NewFilter("teapot", -1<<30, func(next Transport) Transport {
		return TransportFunc(func(req *http.Request) (*http.Response, error) {
			resp, err := next.RoundTrip(req)
			if err == nil {
				resp.StatusCode = http.StatusTeapot
			}

			return resp, err
		})
	})

	c, rec := loggedClient(t, okEngine(), twice, teapot)

	resp, err := c.Get("/").Response(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	rec.RequireRecord(t, slog.LevelInfo, "http request", map[string]any{
		"http.sends": int64(2), "http.status": int64(http.StatusTeapot),
	})
}

// The probe finds its call through the request's context, so a send on a context a Filter put in its
// place reaches the Engine and is not counted.
func TestCallRecordOfAReplacedContext(t *testing.T) {
	t.Parallel()

	replace := NewFilter("replace", 0, func(next Transport) Transport {
		return TransportFunc(func(req *http.Request) (*http.Response, error) {
			return next.RoundTrip(req.WithContext(t.Context()))
		})
	})
	c, rec := loggedClient(t, okEngine(), replace)

	if err := c.Get("/").Do(t.Context()); err != nil {
		t.Fatal(err)
	}

	rec.RequireRecord(t, slog.LevelInfo, "http request not sent", map[string]any{
		"http.sends": int64(0), "http.status": int64(http.StatusOK),
	})
}

// A Client that is another's Engine writes its own record and counts its own sends.
func TestCallRecordOfANestedClient(t *testing.T) {
	t.Parallel()

	inner, innerRec := loggedClient(t,
		httpclienttest.New(t, httpclienttest.Respond(503, ""), httpclienttest.Respond(200, "")), retryOf(t, 2))
	outer, outerRec := loggedClient(t, inner)

	if err := outer.Get("/").Do(t.Context()); err != nil {
		t.Fatal(err)
	}

	if got := onlyRecord(t, innerRec).Attrs["http.sends"]; got != int64(2) {
		t.Errorf("inner http.sends = %v, want 2", got)
	}

	if got := onlyRecord(t, outerRec).Attrs["http.sends"]; got != int64(1) {
		t.Errorf("outer http.sends = %v, want 1", got)
	}
}

// The token request is recorded by the Client it is sent through, apart from the call that needs
// the token.
func TestCallRecordOfATokenRequest(t *testing.T) {
	t.Parallel()

	tokens, tokenRec := loggedClient(t, httpclienttest.New(t,
		httpclienttest.Respond(200, `{"access_token":"tok","token_type":"Bearer"}`)))

	source, err := ClientCredentials(logBase+"/token", "id", "secret", WithClientCredentialsTransport(tokens))
	if err != nil {
		t.Fatal(err)
	}

	c, rec := loggedClient(t, httpclienttest.New(t, httpclienttest.Respond(200, "")), must(t)(OAuth2(source)))

	if err := c.Get("/items").Do(t.Context()); err != nil {
		t.Fatal(err)
	}

	for path, r := range map[string]logtest.Record{"/token": onlyRecord(t, tokenRec), "/items": onlyRecord(t, rec)} {
		if r.Attrs["http.sends"] != int64(1) || r.Attrs["http.path"] != path {
			t.Errorf("record = %+v, want one send to %s", r, path)
		}
	}
}

func TestCallRecordOfARedirectIsOneSend(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/from" {
			http.Redirect(w, r, "/to", http.StatusFound)
		}
	}))
	defer server.Close()

	logger, rec := recordingLogger()

	c, err := New(WithLogger(logger), WithBaseURL(server.URL))
	if err != nil {
		t.Fatal(err)
	}

	if err := c.Get("/from").Do(t.Context()); err != nil {
		t.Fatal(err)
	}

	onlyRecord(t, rec)
	rec.RequireRecord(t, slog.LevelInfo, "http request", map[string]any{
		"http.sends": int64(1), "http.path": "/from", "http.status": int64(200),
	})
}

func TestCallRecordOfAnEngineRefusal(t *testing.T) {
	t.Parallel()

	c, rec := loggedClient(t, NewEngine(RedirectPolicy{}))

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, logBase, nil)
	if err != nil {
		t.Fatal(err)
	}

	req.Host = "other.test"

	resp, err := c.RoundTrip(req)
	if err == nil {
		_ = resp.Body.Close()
	}

	var refused *ConfigError
	if !errors.As(err, &refused) {
		t.Fatalf("err = %v, want a *ConfigError", err)
	}

	rec.RequireRecord(t, slog.LevelError, "http request not sent", map[string]any{"http.sends": int64(0)})
}

func TestCallRecordKeepsTheURLAndTheTextOfAnError(t *testing.T) {
	t.Parallel()

	failed := fmt.Errorf("attempt 2: %w", &url.Error{Op: "Get", URL: logBase + "/items?page=2", Err: io.ErrUnexpectedEOF})
	c, rec := loggedClient(t, httpclienttest.New(t, httpclienttest.Fail(failed)))

	if err := c.Get("/items").Do(t.Context()); !errors.Is(err, failed) {
		t.Fatalf("err = %v, want the Engine's error", err)
	}

	got := onlyRecord(t, rec)
	if logged, _ := got.Attrs["err"].(error); logged != failed {
		t.Errorf("err = %v, want %v", logged, failed)
	}

	if query, ok := got.Attrs["http.query"]; ok {
		t.Errorf("http.query = %v, want none for a URL without a query", query)
	}
}

// An http.Client used as the Engine reports a malformed response header in a cause that quotes it.
func TestCallRecordReplacesACauseQuotingAHeader(t *testing.T) {
	t.Parallel()

	const target = logBase + "/items?page=2"

	cause := errors.New("malformed MIME header line: Set-Cookie session=hunter2")
	failed := &url.Error{Op: "Get", URL: target, Err: cause}
	c, rec := loggedClient(t, httpclienttest.New(t, httpclienttest.Fail(fmt.Errorf("attempt 2: %w", failed))))

	if err := c.Get("/items").Do(t.Context()); !errors.Is(err, failed) || failed.Err != cause {
		t.Fatalf("err = %v, want the Engine's error unchanged", err)
	}

	logged, _ := onlyRecord(t, rec).Attrs["err"].(error)
	if want := fmt.Sprintf("Get %q: httpclient: the response carried a malformed header", target); logged == nil || logged.Error() != want {
		t.Errorf("err = %v, want %s", logged, want)
	}
}

// A policy can give up on an attempt that is still in flight, and the record written then counts
// the send.
func TestCallRecordCountsASendInFlight(t *testing.T) {
	t.Parallel()

	started, release, ended := make(chan struct{}), make(chan struct{}), make(chan struct{})
	engine := TransportFunc(func(*http.Request) (*http.Response, error) {
		close(started)
		<-release

		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	})
	abandon := NewFilter("abandon", OrderTimeout, func(next Transport) Transport {
		return TransportFunc(func(req *http.Request) (*http.Response, error) {
			go func() {
				defer close(ended)

				if resp, err := next.RoundTrip(req); err == nil {
					_ = resp.Body.Close()
				}
			}()

			<-started

			return nil, resilience.NewRefusal("api", resilience.ReasonTimeout)
		})
	})

	c, rec := loggedClient(t, engine, abandon)
	err := c.Get("/").Do(t.Context())

	close(release)
	<-ended

	if err == nil {
		t.Fatal("err = nil")
	}

	rec.RequireRecord(t, slog.LevelWarn, "http request", map[string]any{"http.sends": int64(1)})
}
