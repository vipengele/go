package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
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

func newInstallationByID(t *testing.T, a *App, opts ...InstallationOption) *Installation {
	t.Helper()

	i, err := a.InstallationByID(7, opts...)
	if err != nil {
		t.Fatal(err)
	}

	return i
}

// A naming is a way to name the installation 7.
type naming struct {
	installation func(*testing.T, *App, ...InstallationOption) *Installation
	// exchange is the requests of one exchange for its token.
	exchange []string
}

func namings() map[string]naming {
	return map[string]naming{
		"by repository": {newInstallation, []string{lookupLine, tokenLine}},
		"by ID":         {newInstallationByID, []string{tokenLine}},
	}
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
		for name, by := range namings() {
			s := newAPI(t, map[string]http.HandlerFunc{
				lookupLine: answer(200, `{"id":7}`),
				tokenLine:  issue(clock.System()),
				readLine:   answer(200, "{}"),
			})
			i := by.installation(t, newApp(t, newKey(t), s.URL), opts...)

			if err := read(t.Context(), newClient(t, i)); err != nil {
				t.Fatal(err)
			}

			for range 2 {
				if _, _, err := i.Token(t.Context()); err != nil {
					t.Fatal(err)
				}
			}

			wantLines := slices.Concat(by.exchange, []string{readLine}, by.exchange, by.exchange)
			if got := s.lines(); !slices.Equal(got, wantLines) {
				t.Errorf("%s: requests = %q, want %q", name, got, wantLines)
			}

			for n, r := range s.requests {
				if r.line == tokenLine && r.body != want {
					t.Errorf("%s: request %d: body = %q, want %q", name, n, r.body, want)
				}
			}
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

	for name, tc := range map[string]struct {
		id  int64
		opt InstallationOption
	}{
		"an ID of 0":    {0, WithRepositories("r")},
		"a negative ID": {-7, WithRepositories("r")},
		"no repository": {7, WithRepositories()},
		"no permission": {7, WithPermissions(nil)},
	} {
		if i, err := a.InstallationByID(tc.id, tc.opt); i != nil || !isA[*httpclient.ConfigError](err) {
			t.Errorf("by ID, %s: err = %v, want a *httpclient.ConfigError", name, err)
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

// roundTripper is an http.RoundTripper that is a function.
type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// inMemory has s answer without a connection, on which synctest.Wait would never return. The server of s
// is started outside the bubble for the same reason.
func inMemory(s *api) github.Option {
	return github.WithHTTPClient(&http.Client{Transport: roundTripper(func(req *http.Request) (*http.Response, error) {
		req = req.Clone(req.Context())
		if req.Body == nil {
			req.Body = http.NoBody
		}

		w := httptest.NewRecorder()
		s.Config.Handler.ServeHTTP(w, req)

		if err := req.Context().Err(); err != nil {
			return nil, err
		}

		resp := w.Result()
		resp.Request = req

		return resp, nil
	})})
}

// carried returns the token of the last call s got.
func carried(s *api) string {
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, r := range slices.Backward(s.requests) {
		if r.line == readLine {
			return r.jwt
		}
	}

	return ""
}

func TestATokenIsRenewedBesideTheCallsOfItsLastFiveMinutes(t *testing.T) {
	var release chan struct{}

	clk := clocktest.New(start())
	issued := issue(clk)
	s := newAPI(t, map[string]http.HandlerFunc{
		lookupLine: answer(200, `{"id":7}`),
		tokenLine: func(w http.ResponseWriter, r *http.Request) {
			<-release
			issued(w, r)
		},
		readLine: answer(200, "{}"),
	})

	synctest.Test(t, func(t *testing.T) {
		c := newClient(t, newInstallation(t, newApp(t, newKey(t), s.URL, github.WithClock(clk), inMemory(s))), inMemory(s))

		expect := func(token string, exchanges int) {
			t.Helper()

			if err := read(t.Context(), c); err != nil {
				t.Fatal(err)
			}

			synctest.Wait()

			if got, n := carried(s), count(s.lines(), tokenLine); got != token || n != exchanges {
				t.Errorf("at %v the call carries %q after %d exchanges, want %q after %d", clk.Now(), got, n, token, exchanges)
			}
		}

		release = make(chan struct{})
		close(release)
		expect(secretToken+"1", 1)
		clk.Advance(55*time.Minute - time.Nanosecond)
		expect(secretToken+"1", 1)

		// The calls return while the exchange hangs.
		release = make(chan struct{})

		clk.Advance(time.Nanosecond)
		expect(secretToken+"1", 2)
		expect(secretToken+"1", 2)

		close(release)
		synctest.Wait()
		expect(secretToken+"2", 2)
	})
}

func TestACallWithAnExpiredTokenWaitsForTheExchange(t *testing.T) {
	var release chan struct{}

	clk := clocktest.New(start())
	issued := issue(clk)
	s := newAPI(t, map[string]http.HandlerFunc{
		lookupLine: answer(200, `{"id":7}`),
		tokenLine: func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-release:
				issued(w, r)
			case <-r.Context().Done():
			}
		},
		readLine: answer(200, "{}"),
	})

	synctest.Test(t, func(t *testing.T) {
		c := newClient(t, newInstallation(t, newApp(t, newKey(t), s.URL, github.WithClock(clk),
			github.WithTimeout(time.Hour), inMemory(s))), inMemory(s))

		release = make(chan struct{})
		close(release)

		if err := read(t.Context(), c); err != nil {
			t.Fatal(err)
		}

		release = make(chan struct{})

		// This call is sent with the token held. The exchange it starts lasts past the expiry.
		clk.Advance(time.Hour - time.Nanosecond)

		if err := read(t.Context(), c); err != nil {
			t.Fatal(err)
		}

		synctest.Wait()
		clk.Advance(time.Nanosecond)

		result := make(chan error, 1)

		go func() { result <- read(t.Context(), c) }()

		synctest.Wait()
		clk.Advance(exchangeTimeout - 2*time.Nanosecond)
		synctest.Wait()

		if len(result) != 0 || count(s.lines(), readLine) != 2 {
			t.Fatalf("the call does not wait: requests = %q", s.lines())
		}

		close(release)

		if err := <-result; err != nil {
			t.Fatal(err)
		}

		if got, n := carried(s), count(s.lines(), tokenLine); got != secretToken+"2" || n != 2 {
			t.Errorf("the call carries %q after %d exchanges", got, n)
		}
	})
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

	select {
	case <-arrived:
	case err := <-first:
		t.Fatalf("err = %v before an exchange", err)
	}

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

func TestAnExchangeForASuspendedInstallationIsErrSuspended(t *testing.T) {
	s := newAPI(t, map[string]http.HandlerFunc{
		lookupLine: answer(200, `{"id":7}`),
		tokenLine:  answer(403, `{"message":"This installation has been suspended"}`),
	})
	c := newClient(t, newInstallation(t, newApp(t, newKey(t), s.URL)))

	err := read(t.Context(), c)
	if !errors.Is(err, github.ErrSuspended) || !strings.Contains(err.Error(), "no installation token: ") {
		t.Errorf("err = %v", err)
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
		t.Run(name, func(t *testing.T) {
			var failing, revoked atomic.Bool

			clk := clocktest.New(start())
			issued := issue(clk)
			s := newAPI(t, map[string]http.HandlerFunc{
				lookupLine: answer(200, `{"id":7}`),
				tokenLine: func(w http.ResponseWriter, r *http.Request) {
					switch {
					case !failing.Load():
						issued(w, r)
					case tc.retryAfter == "":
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

			synctest.Test(t, func(t *testing.T) {
				c := newClient(t, newInstallation(t, newApp(t, newKey(t), s.URL, github.WithClock(clk),
					github.WithTimeout(time.Hour), inMemory(s))), inMemory(s))

				// expect reads, and checks the token of the request and the exchanges made once none starts.
				expect := func(token string, exchanges int) {
					t.Helper()

					if err := read(t.Context(), c); err != nil {
						t.Fatal(err)
					}

					synctest.Wait()

					if got, n := carried(s), count(s.lines(), tokenLine); got != token || n != exchanges {
						t.Errorf("at %v the call carries %q after %d exchanges, want %q after %d",
							clk.Now(), got, n, token, exchanges)
					}
				}

				expect(secretToken+"1", 1)
				clk.Advance(55 * time.Minute)
				failing.Store(true)
				expect(secretToken+"1", 2)

				if tc.retryAfter == "" {
					clk.Advance(exchangeTimeout)
					synctest.Wait()
				}

				failing.Store(false)
				expect(secretToken+"1", 2)

				// A 401 starts no exchange either, and its call gets the kept error.
				revoked.Store(true)

				if err := read(t.Context(), c); !tc.rejected(err) || count(s.lines(), tokenLine) != 2 {
					t.Errorf("a rejected token: err = %v after %q", err, s.lines())
				}

				revoked.Store(false)
				clk.Advance(tc.kept - time.Nanosecond)
				expect(secretToken+"1", 2)
				clk.Advance(time.Nanosecond)

				// The renewal runs beside the first call, unless the token held has expired.
				if err := read(t.Context(), c); err != nil {
					t.Fatal(err)
				}

				synctest.Wait()
				expect(secretToken+"2", 3)
			})
		})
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

		select {
		case <-arrived:
		case err := <-result:
			t.Fatalf("%s: err = %v before an exchange", line, err)
		}

		clk.Advance(2 * time.Minute)

		if err := <-result; !isA[*httpclient.TokenEndpointError](err) || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s: err = %v", line, err)
		}
	}

	if got, want := s.lines(), []string{lookupLine, lookupLine}; !slices.Equal(got, want) {
		t.Errorf("requests = %q, want %q", got, want)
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

func TestTokenIsNewAtEachCallAndLeavesTheOneHeld(t *testing.T) {
	for name, by := range namings() {
		var logged bytes.Buffer

		clk := clocktest.New(start())
		s := newAPI(t, map[string]http.HandlerFunc{
			lookupLine: answer(200, `{"id":7}`),
			tokenLine:  issue(clk),
			readLine:   answer(200, "{}"),
		})
		i := by.installation(t, newApp(t, newKey(t), s.URL, github.WithClock(clk),
			github.WithLogger(logging.Wrap(
				slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug}), logging.HandlerOptions{}))))
		c := newClient(t, i)

		expectHeld := func() {
			t.Helper()

			if err := read(t.Context(), c); err != nil || carried(s) != secretToken+"1" {
				t.Errorf("%s: the call carries %q, err = %v", name, carried(s), err)
			}
		}

		expectHeld()

		for _, want := range []github.Token{secretToken + "2", secretToken + "3"} {
			clk.Advance(time.Minute)

			token, expiry, err := i.Token(t.Context())
			if err != nil || token != want || !expiry.Equal(clk.Now().Add(time.Hour)) {
				t.Errorf("%s: Token() = %q expiring at %v, %v, want %q", name, string(token), expiry, err, string(want))
			}

			expectHeld()
		}

		if n := clk.Pending(); n != 0 {
			t.Errorf("%s: %d timers are left", name, n)
		}

		if logged.Len() == 0 {
			t.Errorf("%s: nothing is logged", name)
		}

		assertHoldsNone(t, logged.String(), secretToken)
	}
}

func TestAFailedTokenReturnsAtOnceAndIsNotKept(t *testing.T) {
	for failure, tc := range map[string]struct {
		code int
		body string
		is   func(error) bool
	}{
		"a rate limit": {429, "", isA[*github.RateLimitError]},
		"a gone installation": {404, "", func(err error) bool {
			return errors.Is(err, ErrNotInstalled) && errors.Is(err, github.ErrNotFound)
		}},
		"a suspended installation": {403, `{"message":"This installation has been suspended"}`, func(err error) bool {
			return errors.Is(err, github.ErrSuspended)
		}},
		"a malformed answer": {201, `{"token":"` + secretToken + `"}`, func(err error) bool { return err != nil }},
	} {
		for name, by := range namings() {
			var failing atomic.Bool

			// The clock stands still, so a wait would never end.
			clk := clocktest.New(start())
			issued := issue(clk)
			s := newAPI(t, map[string]http.HandlerFunc{
				lookupLine: answer(200, `{"id":7}`),
				tokenLine: func(w http.ResponseWriter, r *http.Request) {
					if !failing.Load() {
						issued(w, r)

						return
					}

					if tc.code == 429 {
						w.Header().Set("Retry-After", "60")
					}

					answer(tc.code, tc.body)(w, r)
				},
				readLine: answer(200, "{}"),
			})
			i := by.installation(t, newApp(t, newKey(t), s.URL, github.WithClock(clk), github.WithRateLimitCeiling(time.Hour)))
			c := newClient(t, i)

			if err := read(t.Context(), c); err != nil {
				t.Fatal(err)
			}

			// In these minutes the Filter keeps the error of an exchange of its own.
			clk.Advance(55 * time.Minute)
			failing.Store(true)

			before := len(s.lines())

			token, expiry, err := i.Token(t.Context())
			if token != "" || !expiry.IsZero() || !tc.is(err) || !strings.HasPrefix(err.Error(), "no installation token: ") {
				t.Errorf("%s, %s: Token() = %q, %v, %v", failure, name, string(token), expiry, err)
			}

			if got := s.lines()[before:]; !slices.Equal(got, by.exchange) {
				t.Errorf("%s, %s: requests = %q, want %q", failure, name, got, by.exchange)
			}

			assertHoldsNone(t, fmt.Sprintf("%v %+v", err, err), secretToken)
			failing.Store(false)

			if _, _, err := i.Token(t.Context()); err != nil {
				t.Errorf("%s, %s: the next Token() = %v", failure, name, err)
			}

			clk.Advance(5 * time.Minute)

			if err := read(t.Context(), c); err != nil || carried(s) != secretToken+"3" {
				t.Errorf("%s, %s: the next call carries %q, err = %v", failure, name, carried(s), err)
			}
		}
	}
}

func TestTokenEndsWithItsCallerAndAfterTwoMinutes(t *testing.T) {
	for end, tc := range map[string]struct {
		end func(*clocktest.Manual, context.CancelCauseFunc)
		is  func(error) bool
	}{
		"the caller": {
			func(_ *clocktest.Manual, cancel context.CancelCauseFunc) { cancel(errors.New("the caller's cause")) },
			func(err error) bool { return errors.Is(err, context.Canceled) },
		},
		"two minutes": {
			func(clk *clocktest.Manual, _ context.CancelCauseFunc) { clk.Advance(2 * time.Minute) },
			func(err error) bool {
				return isA[*httpclient.TokenEndpointError](err) && errors.Is(err, context.DeadlineExceeded) &&
					!errors.Is(err, context.Canceled)
			},
		},
	} {
		for name, by := range namings() {
			arrived := make(chan struct{}, 1)
			clk := clocktest.New(start())
			s := newAPI(t, map[string]http.HandlerFunc{
				lookupLine: answer(200, `{"id":7}`),
				tokenLine: func(_ http.ResponseWriter, r *http.Request) {
					arrived <- struct{}{}

					<-r.Context().Done()
				},
			})
			// No attempt of the exchange times out by itself.
			i := by.installation(t, newApp(t, newKey(t), s.URL, github.WithClock(clk), github.WithTimeout(time.Hour)))

			ctx, cancel := context.WithCancelCause(t.Context())
			result := make(chan error, 1)

			go func() {
				_, _, err := i.Token(ctx)
				result <- err
			}()

			select {
			case <-arrived:
			case err := <-result:
				t.Fatalf("%s, %s: err = %v before an exchange", end, name, err)
			}

			tc.end(clk, cancel)

			if err := <-result; !tc.is(err) || !strings.HasPrefix(err.Error(), "no installation token: ") {
				t.Errorf("%s, %s: err = %v", end, name, err)
			}

			cancel(nil)

			if got := s.lines(); !slices.Equal(got, by.exchange) {
				t.Errorf("%s, %s: requests = %q, want %q", end, name, got, by.exchange)
			}
		}
	}
}
