package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.vipengele.org/commons/clock"
	"go.vipengele.org/commons/clock/clocktest"
	"go.vipengele.org/commons/logging"
	"go.vipengele.org/github"
	"go.vipengele.org/github/internal/rest"
	"go.vipengele.org/httpclient"
)

const (
	lookupLine = "GET /repos/o/r/installation"
	tokenLine  = "POST /app/installations/7/access_tokens"
	tokenBody  = `{"token":"` + secretToken + `","expires_at":"2026-01-02T04:04:05Z"}`
)

func newInstallation(t *testing.T, a *App, opts ...InstallationOption) *Installation {
	t.Helper()

	i, err := a.Installation("o", "r", opts...)
	if err != nil {
		t.Fatal(err)
	}

	return i
}

func TestEachExchangeSignsANewJWTAndLooksUpTheID(t *testing.T) {
	key := newKey(t)
	clock := clocktest.New(start())
	s := newAPI(t, map[string]http.HandlerFunc{
		lookupLine: answer(200, `{"id":7}`),
		tokenLine:  answer(201, tokenBody),
	})
	i := newInstallation(t, newApp(t, key, s.URL, github.WithClock(clock)))

	for range 2 {
		got, err := i.exchange(t.Context())
		if err != nil {
			t.Fatal(err)
		}

		if got.AccessToken != secretToken || !got.Expiry.Equal(start().Add(time.Hour)) {
			t.Errorf("token expiring at %v", got.Expiry)
		}

		clock.Advance(time.Hour)
	}

	if got, want := s.lines(), []string{lookupLine, tokenLine, lookupLine, tokenLine}; !slices.Equal(got, want) {
		t.Fatalf("requests = %q, want %q", got, want)
	}

	for n, at := range []time.Time{start(), start(), start().Add(time.Hour), start().Add(time.Hour)} {
		if exp := claimsOf(t, &key.PublicKey, s.requests[n].jwt)["exp"]; exp != float64(at.Add(9*time.Minute).Unix()) {
			t.Errorf("request %d: exp = %v", n, exp)
		}
	}
}

func TestTheRequestForATokenNamesOnlyWhatNarrowsIt(t *testing.T) {
	names := []string{"r", "s"}
	permissions := map[string]string{"contents": "read"}
	repositories, access := WithRepositories(names...), WithPermissions(permissions)

	// The options hold copies.
	names[0] = "other"
	permissions["contents"] = "write"

	for want, opts := range map[string][]InstallationOption{
		"":                                    nil,
		`{"repositories":["r","s"]}`:          {repositories},
		`{"permissions":{"contents":"read"}}`: {access},
		`{"repositories":["r","s"],"permissions":{"contents":"read"}}`: {repositories, access},
	} {
		s := newAPI(t, map[string]http.HandlerFunc{
			lookupLine: answer(200, `{"id":7}`),
			tokenLine:  answer(201, tokenBody),
		})

		if _, err := newInstallation(t, newApp(t, newKey(t), s.URL), opts...).exchange(t.Context()); err != nil {
			t.Fatal(err)
		}

		if got := s.requests[1].body; got != want {
			t.Errorf("body = %q, want %q", got, want)
		}
	}
}

func TestInstallationRefusesWhatWouldWidenOrMisdirect(t *testing.T) {
	a := newApp(t, newKey(t), "https://api.github.com")

	for name, tc := range map[string]struct {
		owner, repo string
		opt         InstallationOption
	}{
		"no repository":       {"o", "r", WithRepositories()},
		"an empty repository": {"o", "r", WithRepositories("r", "")},
		"nil permissions":     {"o", "r", WithPermissions(nil)},
		"no permission":       {"o", "r", WithPermissions(map[string]string{})},
		"an empty permission": {"o", "r", WithPermissions(map[string]string{"": "read"})},
		"an empty access":     {"o", "r", WithPermissions(map[string]string{"contents": ""})},
		"an empty owner":      {"", "r", WithRepositories("r")},
		"an empty repo":       {"o", "", WithRepositories("r")},
		"a dot":               {".", "r", WithRepositories("r")},
		"two dots":            {"o", "..", WithRepositories("r")},
		"a slash":             {"o", "r/../s", WithRepositories("r")},
	} {
		_, err := a.Installation(tc.owner, tc.repo, tc.opt)

		var config *httpclient.ConfigError
		if !errors.As(err, &config) {
			t.Errorf("%s: err = %v, want a *httpclient.ConfigError", name, err)
		}
	}
}

func TestTheOwnerAndTheRepoAreEscaped(t *testing.T) {
	s := newAPI(t, map[string]http.HandlerFunc{"GET /repos/o%3Fa/r%23b%252e/installation": answer(404, "")})

	i, err := newApp(t, newKey(t), s.URL).Installation("o?a", "r#b%2e")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := i.exchange(t.Context()); !errors.Is(err, ErrNotInstalled) {
		t.Errorf("err = %v", err)
	}
}

func TestARepositoryWithoutTheAppIsErrNotInstalled(t *testing.T) {
	s := newAPI(t, map[string]http.HandlerFunc{lookupLine: answer(404, `{"message":"Not Found"}`)})
	i := newInstallation(t, newApp(t, newKey(t), s.URL))
	_, err := i.exchange(t.Context())

	var status *github.StatusError
	if !errors.Is(err, ErrNotInstalled) || !errors.As(err, &status) || status.StatusCode != http.StatusNotFound {
		t.Errorf("err = %v", err)
	}

	if id, err := i.lookUpID(t.Context()); err == nil || id != 0 {
		t.Errorf("lookUpID() = %d, %v, want 0 and an error", id, err)
	}
}

func TestAnExchangeAsksForTheTokenOfTheInstallationTheLookupAnswers(t *testing.T) {
	const otherTokenLine = "POST /app/installations/8/access_tokens"

	for name, tc := range map[string]struct {
		lookup http.HandlerFunc
		want   error
		lines  []string
	}{
		"another installation": {answer(200, `{"id":8}`), nil, []string{lookupLine, otherTokenLine}},
		"no installation":      {answer(404, ""), ErrNotInstalled, []string{lookupLine}},
	} {
		var changed atomic.Bool

		// The first installation still issues tokens after the lookup stops answering it.
		s := newAPI(t, map[string]http.HandlerFunc{
			lookupLine: func(w http.ResponseWriter, r *http.Request) {
				if changed.Load() {
					tc.lookup(w, r)

					return
				}

				answer(200, `{"id":7}`)(w, r)
			},
			tokenLine:      answer(201, tokenBody),
			otherTokenLine: answer(201, tokenBody),
		})
		i := newInstallation(t, newApp(t, newKey(t), s.URL))

		if _, err := i.exchange(t.Context()); err != nil {
			t.Fatal(err)
		}

		changed.Store(true)

		before := len(s.lines())
		if _, err := i.exchange(t.Context()); !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", name, err, tc.want)
		}

		if got := s.lines()[before:]; !slices.Equal(got, tc.lines) {
			t.Errorf("%s: requests = %q, want %q", name, got, tc.lines)
		}
	}
}

func TestAnIDThatIsGoneRightAfterItsLookupIsErrNotInstalled(t *testing.T) {
	s := newAPI(t, map[string]http.HandlerFunc{lookupLine: answer(200, `{"id":7}`), tokenLine: answer(404, "")})
	_, err := newInstallation(t, newApp(t, newKey(t), s.URL)).exchange(t.Context())

	if !errors.Is(err, ErrNotInstalled) || !isA[*github.StatusError](err) {
		t.Errorf("err = %v", err)
	}

	if got, want := s.lines(), []string{lookupLine, tokenLine}; !slices.Equal(got, want) {
		t.Errorf("requests = %q, want %q", got, want)
	}
}

func TestARateLimitedExchangeReturnsAtOnce(t *testing.T) {
	limited := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "1")
		answer(429, "")(w, r)
	}

	for name, handlers := range map[string]map[string]http.HandlerFunc{
		"the lookup": {lookupLine: limited},
		"the token":  {lookupLine: answer(200, `{"id":7}`), tokenLine: limited},
	} {
		s := newAPI(t, handlers)
		// The clock stands still, so a wait would never end.
		a := newApp(t, newKey(t), s.URL, github.WithClock(clocktest.New(start())), github.WithRateLimitCeiling(time.Hour))
		_, err := newInstallation(t, a).exchange(t.Context())

		var limit *github.RateLimitError
		if !errors.As(err, &limit) || len(s.lines()) != len(handlers) {
			t.Errorf("%s: err = %v after %q", name, err, s.lines())
		}
	}
}

func TestATokenLostOnTheWayIsAskedForAgain(t *testing.T) {
	var failed atomic.Bool

	s := newAPI(t, map[string]http.HandlerFunc{
		lookupLine: answer(200, `{"id":7}`),
		tokenLine: func(w http.ResponseWriter, r *http.Request) {
			if !failed.Swap(true) {
				answer(502, "")(w, r)

				return
			}

			answer(201, tokenBody)(w, r)
		},
	})

	if _, err := newInstallation(t, newApp(t, newKey(t), s.URL)).exchange(t.Context()); err != nil {
		t.Error(err)
	}
}

func TestAnExchangeSendsAReadAgainAfterAnUnavailableAnswerThatNamesATime(t *testing.T) {
	for name, line := range map[string]string{"the lookup": lookupLine, "the token": tokenLine} {
		var failed atomic.Bool

		handlers := map[string]http.HandlerFunc{
			lookupLine: answer(200, `{"id":7}`),
			tokenLine:  answer(201, tokenBody),
		}
		succeeds := handlers[line]
		handlers[line] = func(w http.ResponseWriter, r *http.Request) {
			if !failed.Swap(true) {
				w.Header().Set("Retry-After", "1")
				answer(503, "")(w, r)

				return
			}

			succeeds(w, r)
		}
		s := newAPI(t, handlers)

		got, err := newInstallation(t, newApp(t, newKey(t), s.URL)).exchange(t.Context())
		if err != nil || got.AccessToken != secretToken || count(s.lines(), line) != 2 {
			t.Errorf("%s: err = %v after %q", name, err, s.lines())
		}
	}
}

func TestAMalformedAnswerIsAnErrorThatQuotesNoToken(t *testing.T) {
	for _, body := range []string{
		``,
		`{"expires_at":"2026-01-02T04:04:05Z"}`,
		`{"token":"` + secretToken + `"}`,
		`{"token":"` + secretToken + `","expires_at":null}`,
		`{"token":"x","expires_at":"` + secretToken + `"}`,
	} {
		s := newAPI(t, map[string]http.HandlerFunc{
			lookupLine: answer(200, `{"id":7}`),
			tokenLine:  answer(201, body),
		})

		got, err := newInstallation(t, newApp(t, newKey(t), s.URL)).exchange(t.Context())
		if err == nil || got != (httpclient.Token{}) {
			t.Errorf("%s: no error", body)

			continue
		}

		assertHoldsNone(t, err.Error(), secretToken)
	}

	s := newAPI(t, map[string]http.HandlerFunc{lookupLine: answer(200, `{}`)})
	i := newInstallation(t, newApp(t, newKey(t), s.URL))
	if _, err := i.exchange(t.Context()); err == nil {
		t.Error("an answer without an id is no error")
	}

	if id, err := i.lookUpID(t.Context()); err == nil || id != 0 {
		t.Errorf("lookUpID() = %d, %v, want 0 and an error", id, err)
	}
}

const (
	readLine  = "GET /x"
	writeLine = "POST /x"
)

// newClient returns a client on the API URL of i's App that authenticates with i.
func newClient(t *testing.T, i *Installation, opts ...rest.Option) *rest.Client {
	t.Helper()

	filter, err := i.Filter(i.app.apiURL)
	if err != nil {
		t.Fatal(err)
	}

	c, err := rest.New("tool", filter, append([]rest.Option{
		rest.WithAPIURL(i.app.apiURL), rest.WithClock(i.app.clock), rest.WithLogger(logging.Discard()),
	}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}

	return c
}

// calls returns the two ways to send a request through c, by the line the API gets.
func calls(c *rest.Client) map[string]func(context.Context) error {
	return map[string]func(context.Context) error{
		readLine:  func(ctx context.Context) error { return read(ctx, c) },
		writeLine: func(ctx context.Context) error { return write(ctx, c) },
	}
}

func read(ctx context.Context, c *rest.Client) error {
	_, err := c.Read(ctx, rest.Request{Method: http.MethodGet, Path: "/x"})

	return err
}

func write(ctx context.Context, c *rest.Client) error {
	_, err := c.Write(ctx, rest.Request{Method: http.MethodPost, Path: "/x", Body: map[string]string{"a": "b"}})

	return err
}

// issue answers with a token that expires in an hour of c: secretToken followed by its number.
func issue(c clock.Clock) http.HandlerFunc {
	var issued atomic.Int32

	return func(w http.ResponseWriter, r *http.Request) {
		answer(201, fmt.Sprintf(`{"token":"%s%d","expires_at":%q}`,
			secretToken, issued.Add(1), c.Now().Add(time.Hour).Format(time.RFC3339)))(w, r)
	}
}

func count(lines []string, line string) int {
	n := 0

	for _, l := range lines {
		if l == line {
			n++
		}
	}

	return n
}

func TestConcurrentCallsOfEveryClientMakeOneExchange(t *testing.T) {
	const callers = 40

	var started sync.WaitGroup
	started.Add(callers)

	clk := clocktest.New(start())
	s := newAPI(t, map[string]http.HandlerFunc{
		lookupLine: func(w http.ResponseWriter, r *http.Request) {
			// The exchange goes on only once every caller is on its way.
			started.Wait()
			answer(200, `{"id":7}`)(w, r)
		},
		tokenLine: issue(clk),
		readLine:  answer(200, "{}"),
	})
	i := newInstallation(t, newApp(t, newKey(t), s.URL, github.WithClock(clk)))
	duplicate := *i
	clients := []*rest.Client{newClient(t, i), newClient(t, i), newClient(t, &duplicate)}

	var done sync.WaitGroup

	for n := range callers {
		done.Go(func() {
			started.Done()

			if err := read(t.Context(), clients[n%len(clients)]); err != nil {
				t.Error(err)
			}
		})
	}

	done.Wait()

	lines := s.lines()
	if count(lines, lookupLine) != 1 || count(lines, tokenLine) != 1 || count(lines, readLine) != callers {
		t.Errorf("requests = %q", lines)
	}

	for _, r := range s.requests {
		if r.line == readLine && r.jwt != secretToken+"1" {
			t.Errorf("a call carries %q", r.jwt)
		}
	}
}

func TestATokenIsRenewedFiveMinutesBeforeItExpires(t *testing.T) {
	clk := clocktest.New(start())
	s := newAPI(t, map[string]http.HandlerFunc{
		lookupLine: answer(200, `{"id":7}`),
		tokenLine:  issue(clk),
		readLine:   answer(200, "{}"),
	})
	c := newClient(t, newInstallation(t, newApp(t, newKey(t), s.URL, github.WithClock(clk))))

	for _, step := range []struct {
		advance time.Duration
		want    string
	}{
		{0, secretToken + "1"},
		{55*time.Minute - time.Nanosecond, secretToken + "1"},
		{time.Nanosecond, secretToken + "2"},
	} {
		clk.Advance(step.advance)

		if err := read(t.Context(), c); err != nil {
			t.Fatal(err)
		}

		if got := s.requests[len(s.requests)-1].jwt; got != step.want {
			t.Errorf("at %v the call carries %q, want %q", clk.Now(), got, step.want)
		}
	}
}

func TestACancelledCallerLeavesTheExchangeToTheOthers(t *testing.T) {
	arrived, release := make(chan struct{}, 1), make(chan struct{})
	clk := clocktest.New(start())
	s := newAPI(t, map[string]http.HandlerFunc{
		lookupLine: func(w http.ResponseWriter, r *http.Request) {
			arrived <- struct{}{}

			<-release
			answer(200, `{"id":7}`)(w, r)
		},
		tokenLine: issue(clk),
		readLine:  answer(200, "{}"),
	})
	c := newClient(t, newInstallation(t, newApp(t, newKey(t), s.URL, github.WithClock(clk))))

	ctx, cancel := context.WithCancel(t.Context())
	first, others := make(chan error, 1), make(chan error, 5)

	go func() { first <- read(ctx, c) }()

	<-arrived

	for range cap(others) {
		go func() { others <- read(t.Context(), c) }()
	}

	cancel()

	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Errorf("the cancelled call: err = %v", err)
	}

	close(release)

	for range cap(others) {
		if err := <-others; err != nil {
			t.Error(err)
		}
	}

	lines := s.lines()
	if count(lines, lookupLine) != 1 || count(lines, tokenLine) != 1 || count(lines, readLine) != cap(others) {
		t.Errorf("requests = %q", lines)
	}
}

func TestA401ExchangesOnceAndSendsTheRequestAgain(t *testing.T) {
	key := newKey(t)

	for name, tc := range map[string]struct {
		accepted string
		rejected bool
	}{
		"a revoked token": {secretToken + "2", false},
		"every token":     {"", true},
	} {
		for _, line := range []string{readLine, writeLine} {
			clk := clocktest.New(start())
			s := newAPI(t, map[string]http.HandlerFunc{
				lookupLine: answer(200, `{"id":7}`),
				tokenLine:  issue(clk),
				line: func(w http.ResponseWriter, r *http.Request) {
					if r.Header.Get("Authorization") != "Bearer "+tc.accepted {
						answer(401, `{"message":"Bad credentials"}`)(w, r)

						return
					}

					answer(200, "{}")(w, r)
				},
			})
			c := newClient(t, newInstallation(t, newApp(t, key, s.URL, github.WithClock(clk))))
			err := calls(c)[line](t.Context())

			var rejected *github.TokenRejectedError
			if errors.As(err, &rejected) != tc.rejected || (err != nil) != tc.rejected {
				t.Errorf("%s, %s: err = %v", name, line, err)
			}

			if got, want := s.lines(), []string{lookupLine, tokenLine, line, lookupLine, tokenLine, line}; !slices.Equal(got, want) {
				t.Fatalf("%s, %s: requests = %q, want %q", name, line, got, want)
			}

			first, second := s.requests[2], s.requests[5]
			if first.jwt != secretToken+"1" || second.jwt != secretToken+"2" || first.body != second.body {
				t.Errorf("%s, %s: sent %+v, then %+v", name, line, first, second)
			}

			if line == writeLine && first.body != `{"a":"b"}` {
				t.Errorf("%s: body = %q", name, first.body)
			}

			// The App's JWT authenticates each request of an exchange, also while a token is held.
			for _, n := range []int{0, 1, 3, 4} {
				claimsOf(t, &key.PublicKey, s.requests[n].jwt)
			}
		}
	}
}

func TestAFailedExchangeReachesTheCallerAtOnce(t *testing.T) {
	limited := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "1")
		answer(429, "")(w, r)
	}

	for name, tc := range map[string]struct {
		lookup http.HandlerFunc
		is     func(error) bool
	}{
		"a rate limit":    {limited, isA[*github.RateLimitError]},
		"a rejected JWT":  {answer(401, ""), isA[*github.TokenRejectedError]},
		"a missing App":   {answer(404, ""), func(err error) bool { return errors.Is(err, ErrNotInstalled) }},
		"another refusal": {answer(403, ""), func(err error) bool { return errors.Is(err, github.ErrForbidden) }},
	} {
		s := newAPI(t, map[string]http.HandlerFunc{lookupLine: tc.lookup})
		// The clock stands still, so a wait or a backoff would never end.
		a := newApp(t, newKey(t), s.URL, github.WithClock(clocktest.New(start())))
		c := newClient(t, newInstallation(t, a), rest.WithRateLimitCeiling(time.Hour))

		for line, call := range calls(c) {
			before := len(s.lines())
			err := call(t.Context())

			var status *github.StatusError
			if !tc.is(err) || !errors.As(err, &status) || status.Path != "/repos/o/r/installation" {
				t.Errorf("%s, %s: err = %v", name, line, err)
			}

			if got := s.lines()[before:]; !slices.Equal(got, []string{lookupLine}) {
				t.Errorf("%s, %s: requests = %q", name, line, got)
			}
		}
	}
}

func TestAFailedExchangeForARejectedTokenIsRepeatedByTheNextCall(t *testing.T) {
	clk := clocktest.New(start())
	issued := issue(clk)

	var exchanges atomic.Int32

	s := newAPI(t, map[string]http.HandlerFunc{
		lookupLine: answer(200, `{"id":7}`),
		tokenLine: func(w http.ResponseWriter, r *http.Request) {
			if exchanges.Add(1) == 2 {
				w.Header().Set("Retry-After", "60")
				answer(429, "")(w, r)

				return
			}

			issued(w, r)
		},
		readLine: func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") == "Bearer "+secretToken+"1" {
				answer(401, "")(w, r)

				return
			}

			answer(200, "{}")(w, r)
		},
	})
	c := newClient(t, newInstallation(t, newApp(t, newKey(t), s.URL, github.WithClock(clk))))

	if err := read(t.Context(), c); !isA[*github.RateLimitError](err) {
		t.Errorf("the rejected token: err = %v", err)
	}

	if err := read(t.Context(), c); err != nil || exchanges.Load() != 3 {
		t.Errorf("the next call: err = %v after %q", err, s.lines())
	}
}

func TestAFailedRenewalIsNotRepeatedAtOnceWhileATokenIsHeld(t *testing.T) {
	for name, tc := range map[string]struct {
		// retryAfter is the header of the 429 that answers the renewal, which hangs when it is empty.
		retryAfter string
		kept       time.Duration
		rejected   func(error) bool
	}{
		"a rate limit":                       {"60", time.Minute, isA[*github.RateLimitError]},
		"a rate limit longer than the token": {"99999999999999999999", 5 * time.Minute, isA[*github.RateLimitError]},
		"a timeout": {"", 30 * time.Second, func(err error) bool {
			return isA[*httpclient.TokenEndpointError](err) && errors.Is(err, context.DeadlineExceeded) &&
				!errors.Is(err, context.Canceled)
		}},
	} {
		var failing, revoked atomic.Bool

		arrived := make(chan struct{}, 1)
		clk := clocktest.New(start())
		issued := issue(clk)
		s := newAPI(t, map[string]http.HandlerFunc{
			lookupLine: answer(200, `{"id":7}`),
			tokenLine: func(w http.ResponseWriter, r *http.Request) {
				switch {
				case !failing.Load():
					issued(w, r)
				case tc.retryAfter == "":
					arrived <- struct{}{}

					<-r.Context().Done()
				default:
					w.Header().Set("Retry-After", tc.retryAfter)
					answer(429, "")(w, r)
				}
			},
			readLine: func(w http.ResponseWriter, r *http.Request) {
				if revoked.Load() {
					answer(401, "")(w, r)

					return
				}

				answer(200, "{}")(w, r)
			},
		})
		c := newClient(t, newInstallation(t, newApp(t, newKey(t), s.URL, github.WithClock(clk), github.WithTimeout(time.Hour))))

		// expect reads and checks the token of the request and the exchanges made so far.
		expect := func(token string, exchanges int) {
			t.Helper()

			result := make(chan error, 1)

			go func() { result <- read(t.Context(), c) }()

			select {
			case err := <-result:
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
			case <-arrived:
				clk.Advance(renewalTimeout)

				if err := <-result; err != nil {
					t.Fatalf("%s: %v", name, err)
				}
			}

			s.mu.Lock()
			got := s.requests[len(s.requests)-1].jwt
			s.mu.Unlock()

			if n := count(s.lines(), tokenLine); got != token || n != exchanges {
				t.Errorf("%s: at %v the call carries %q after %d exchanges, want %q after %d",
					name, clk.Now(), got, n, token, exchanges)
			}
		}

		expect(secretToken+"1", 1)
		clk.Advance(55 * time.Minute)
		failing.Store(true)
		expect(secretToken+"1", 2)
		expect(secretToken+"1", 2)

		// A 401 meets the kept error too.
		revoked.Store(true)

		if err := read(t.Context(), c); !tc.rejected(err) || count(s.lines(), tokenLine) != 2 {
			t.Errorf("%s: a rejected token: err = %v after %q", name, err, s.lines())
		}

		revoked.Store(false)
		failing.Store(false)
		clk.Advance(tc.kept - time.Nanosecond)
		expect(secretToken+"1", 2)
		clk.Advance(time.Nanosecond)
		expect(secretToken+"2", 3)
	}
}

func isA[E error](err error) bool {
	_, ok := errors.AsType[E](err)

	return ok
}

func TestAnExchangeThatTimesOutIsATokenEndpointError(t *testing.T) {
	arrived := make(chan struct{}, 1)
	clk := clocktest.New(start())
	s := newAPI(t, map[string]http.HandlerFunc{lookupLine: func(_ http.ResponseWriter, r *http.Request) {
		arrived <- struct{}{}

		<-r.Context().Done()
	}})
	// No attempt of the exchange times out by itself. The client keeps its timeout of 30 seconds, which
	// does not cut a call that waits for the exchange.
	c := newClient(t, newInstallation(t, newApp(t, newKey(t), s.URL, github.WithClock(clk), github.WithTimeout(time.Hour))))

	for line, call := range calls(c) {
		result := make(chan error, 1)

		go func() { result <- call(t.Context()) }()

		<-arrived
		clk.Advance(2 * time.Minute)

		if err := <-result; !isA[*httpclient.TokenEndpointError](err) || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s: err = %v", line, err)
		}
	}

	if got, want := s.lines(), []string{lookupLine, lookupLine}; !slices.Equal(got, want) {
		t.Errorf("requests = %q, want %q", got, want)
	}
}

// roundTripper is an http.RoundTripper that is a function.
type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestAnExchangeHasLessTimeWhileTheLastTokenIsDueForRenewal(t *testing.T) {
	const renewed, expired = 55 * time.Minute, time.Hour

	for name, tc := range map[string]struct {
		// at is the age of the last token when the call starts, negative for no token.
		at time.Duration
		// rejected has the API answer the last token with a 401, once took has passed.
		rejected bool
		took     time.Duration
		bound    time.Duration
		// sent reports whether the call is sent with the last token after the exchange.
		sent bool
	}{
		"no token":                         {at: -1, bound: 2 * time.Minute},
		"a 401 just before the renewal":    {at: renewed - time.Nanosecond, rejected: true, bound: 2 * time.Minute},
		"a 401 when the renewal is due":    {at: renewed - time.Nanosecond, rejected: true, took: time.Nanosecond, bound: 10 * time.Second},
		"a renewal that is just due":       {at: renewed, bound: 10 * time.Second, sent: true},
		"a renewal just before the expiry": {at: expired - time.Nanosecond, bound: 10 * time.Second},
		"a token that has just expired":    {at: expired, bound: 2 * time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			var hanging, rejecting atomic.Bool

			clk := clocktest.New(start())
			s := newAPI(t, map[string]http.HandlerFunc{
				lookupLine: answer(200, `{"id":7}`),
				tokenLine:  issue(clk),
				readLine: func(w http.ResponseWriter, r *http.Request) {
					if rejecting.Load() {
						clk.Advance(tc.took)
						answer(401, "")(w, r)

						return
					}

					answer(200, "{}")(w, r)
				},
			})

			// An Advance that reaches the bound ends the context of the hanging request before it returns.
			exchanges := make(chan context.Context, 1)
			transport := roundTripper(func(req *http.Request) (*http.Response, error) {
				if !hanging.Load() {
					return http.DefaultTransport.RoundTrip(req)
				}

				exchanges <- req.Context()

				<-req.Context().Done()

				return nil, req.Context().Err()
			})
			c := newClient(t, newInstallation(t, newApp(t, newKey(t), s.URL, github.WithClock(clk),
				github.WithTimeout(time.Hour), github.WithHTTPClient(&http.Client{Transport: transport}))))

			if tc.at >= 0 {
				if err := read(t.Context(), c); err != nil {
					t.Fatal(err)
				}

				clk.Advance(tc.at)
			}

			hanging.Store(true)
			rejecting.Store(tc.rejected)

			result := make(chan error, 1)

			go func() { result <- read(t.Context(), c) }()

			exchange := <-exchanges

			clk.Advance(tc.bound - time.Nanosecond)

			if exchange.Err() != nil {
				t.Fatalf("the exchange ended before %v", tc.bound)
			}

			clk.Advance(time.Nanosecond)

			if exchange.Err() == nil {
				t.Fatalf("the exchange goes on after %v", tc.bound)
			}

			err := <-result
			if tc.sent {
				if err != nil {
					t.Fatal(err)
				}

				if got := s.requests[len(s.requests)-1]; got.line != readLine || got.jwt != secretToken+"1" {
					t.Errorf("sent %+v, want the call with the last token", got)
				}

				return
			}

			if !isA[*httpclient.TokenEndpointError](err) || !errors.Is(err, context.DeadlineExceeded) ||
				errors.Is(err, context.Canceled) {
				t.Errorf("err = %v", err)
			}
		})
	}
}

func TestALostConnectionIsSentAgainForAReadOnly(t *testing.T) {
	s := newAPI(t, map[string]http.HandlerFunc{
		lookupLine: answer(200, `{"id":7}`),
		tokenLine:  issue(clock.System()),
		readLine:   answer(200, "{}"),
	})
	i := newInstallation(t, newApp(t, newKey(t), s.URL))

	for line, want := range map[string]int32{readLine: 2, writeLine: 1} {
		var sent atomic.Int32

		c := newClient(t, i, rest.WithHTTPClient(&http.Client{
			Transport: httpclient.TransportFunc(func(r *http.Request) (*http.Response, error) {
				if sent.Add(1) == 1 {
					return nil, io.ErrUnexpectedEOF
				}

				return http.DefaultTransport.RoundTrip(r)
			}),
		}))

		if err := calls(c)[line](t.Context()); (err != nil) != (want == 1) || sent.Load() != want {
			t.Errorf("%s: err = %v after %d requests, want %d", line, err, sent.Load(), want)
		}
	}
}

func TestAClientOnAnotherAPIURLIsRefused(t *testing.T) {
	i := newInstallation(t, newApp(t, newKey(t), "https://github.example.com/api/v3/"))

	for _, apiURL := range []string{
		"https://api.github.com",
		"https://github.example.com:8443/api/v3",
		"http://github.example.com/api/v3",
		"https://github.example.com/api/v4",
	} {
		if _, err := github.NewClient("tool", i, github.WithAPIURL(apiURL)); !isA[*httpclient.ConfigError](err) {
			t.Errorf("%s: err = %v, want a *httpclient.ConfigError", apiURL, err)
		}
	}

	if _, err := github.NewClient("tool", i, github.WithAPIURL("https://github.example.com/api/v3")); err != nil {
		t.Error(err)
	}
}

func TestAnExchangeHasNoneOfTheCallersAttributes(t *testing.T) {
	type valueKey struct{}

	mark := httpclient.NewKey[bool]("mark")
	s := newAPI(t, map[string]http.HandlerFunc{lookupLine: answer(200, `{"id":7}`), tokenLine: answer(403, "")})

	var sent atomic.Int32

	a := newApp(t, newKey(t), s.URL, github.WithHTTPClient(&http.Client{
		Transport: httpclient.TransportFunc(func(r *http.Request) (*http.Response, error) {
			sent.Add(1)

			if _, ok := mark.Get(httpclient.AttributesFrom(r.Context())); ok {
				t.Errorf("%s %s has the caller's attributes", r.Method, r.URL.Path)
			}

			if r.Context().Value(valueKey{}) != "value" {
				t.Errorf("%s %s has not the other values of the caller's context", r.Method, r.URL.Path)
			}

			return http.DefaultTransport.RoundTrip(r)
		}),
	}))

	ctx := httpclient.WithAttributes(context.WithValue(t.Context(), valueKey{}, "value"))
	attributes := httpclient.AttributesFrom(ctx)
	mark.Set(attributes, true)

	if err := read(ctx, newClient(t, newInstallation(t, a))); !errors.Is(err, github.ErrForbidden) || sent.Load() != 2 {
		t.Fatalf("err = %v after %d requests", err, sent.Load())
	}

	// The caller's own request is never sent, so any attempts counted are those of the exchange.
	if n, ok := httpclient.Attempts(attributes); ok {
		t.Errorf("the exchange wrote %d attempts to the caller's attributes", n)
	}
}

func TestWhatHoldsATokenIsFormattedWithoutIt(t *testing.T) {
	s := newAPI(t, map[string]http.HandlerFunc{
		lookupLine: answer(200, `{"id":7}`),
		tokenLine:  issue(clock.System()),
		readLine:   answer(200, "{}"),
	})
	i := newInstallation(t, newApp(t, newKey(t), s.URL))
	c := newClient(t, i)

	if err := read(t.Context(), c); err != nil {
		t.Fatal(err)
	}

	client, err := github.NewClient("tool", i, github.WithAPIURL(s.URL))
	if err != nil {
		t.Fatal(err)
	}

	for _, value := range []any{i.filter, c, client, *client, struct{ i Installation }{*i}} {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x"} {
			assertHoldsNone(t, fmt.Sprintf(verb, value), secretToken, fmt.Sprintf("%x", secretToken))
		}
	}
}
