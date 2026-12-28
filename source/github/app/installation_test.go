package app

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"go.vipengele.org/commons/clock/clocktest"
	"go.vipengele.org/github"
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

func TestEachExchangeSignsANewJWTAndTheIDIsLookedUpOnce(t *testing.T) {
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

	if got, want := s.lines(), []string{lookupLine, tokenLine, tokenLine}; !slices.Equal(got, want) {
		t.Fatalf("requests = %q, want %q", got, want)
	}

	for n, at := range []time.Time{start(), start(), start().Add(time.Hour)} {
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
	_, err := newInstallation(t, newApp(t, newKey(t), s.URL)).exchange(t.Context())

	var status *github.StatusError
	if !errors.Is(err, ErrNotInstalled) || !errors.As(err, &status) || status.StatusCode != http.StatusNotFound {
		t.Errorf("err = %v", err)
	}
}

func TestAnIDThatIsGoneIsLookedUpAgain(t *testing.T) {
	var lookups atomic.Int32

	s := newAPI(t, map[string]http.HandlerFunc{
		lookupLine: func(w http.ResponseWriter, r *http.Request) {
			answer(200, fmt.Sprintf(`{"id":%d}`, 5+lookups.Add(1)))(w, r)
		},
		"POST /app/installations/6/access_tokens": answer(404, ""),
		tokenLine: answer(201, tokenBody),
	})
	i := newInstallation(t, newApp(t, newKey(t), s.URL))

	if _, err := i.exchange(t.Context()); !errors.Is(err, github.ErrNotFound) || errors.Is(err, ErrNotInstalled) {
		t.Errorf("err = %v, want a plain 404", err)
	}

	if _, err := i.exchange(t.Context()); err != nil {
		t.Errorf("the exchange with the new id: %v", err)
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
	if _, err := newInstallation(t, newApp(t, newKey(t), s.URL)).exchange(t.Context()); err == nil {
		t.Error("an answer without an id is no error")
	}
}
