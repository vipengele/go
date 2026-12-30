package oauth_test

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"runtime"
	"strings"
	"testing"
	"time"

	"go.vipengele.org/commons/clock/clocktest"
	"go.vipengele.org/httpclient"
	"go.vipengele.org/oauth"
)

func TestSignInReturnsTheTokens(t *testing.T) {
	p := newProvider(t)
	now := time.Unix(1000, 0)
	c := p.client(t, oauth.WithClock(clocktest.New(now)))

	var link, page string

	got, err := c.SignIn(testContext(t), func(_ context.Context, l string) error {
		var err error

		link = l
		_, page, err = get(l, true)

		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	want := oauth.Tokens{
		AccessToken: accessToken, RefreshToken: refreshToken,
		IDToken: idToken(time.Unix(2000000000, 0)), Expiry: now.Add(time.Hour),
	}
	if got != want {
		t.Error("the tokens are not those the provider issued")
	}

	if !strings.Contains(page, "go back to the application") {
		t.Errorf("the browser was shown %q", page)
	}

	authorize := p.authorization()
	for name, want := range map[string]string{
		"response_type": "code", "client_id": "client-id", "scope": "openid email",
		"access_type": "offline", "prompt": "consent", "tenant": "one", "code_challenge_method": "S256",
	} {
		if got := authorize.Get(name); got != want {
			t.Errorf("the authorization request has %s=%q, want %q", name, got, want)
		}
	}

	redirect, err := url.Parse(authorize.Get("redirect_uri"))
	if err != nil || redirect.Hostname() != "127.0.0.1" || redirect.Path != "/callback" {
		t.Errorf("the redirect URI is %q", authorize.Get("redirect_uri"))
	}

	// The link becomes an argument of the program that opens the browser.
	for _, name := range []string{"state", "code_challenge"} {
		if strings.Contains(link, authorize.Get(name)) {
			t.Errorf("the link holds the %s", name)
		}
	}

	checkClosed(t, link)
}

func TestSignInWithoutASecretSendsNone(t *testing.T) {
	p := newProvider(t)

	c, err := oauth.New(p.config())
	if err != nil {
		t.Fatal(err)
	}

	// This provider wants the secret, so it refuses.
	_, err = c.SignIn(testContext(t), browse)

	var refused *httpclient.TokenRefusedError
	if !errors.As(err, &refused) || refused.Code != "invalid_client" {
		t.Errorf("SignIn: %v", err)
	}

	if form := p.forms()[0]; form.Has("client_secret") {
		t.Error("the form has a client_secret")
	}
}

func TestSignInUsesNewValuesEachTime(t *testing.T) {
	p := newProvider(t)
	c := p.client(t)
	seen := map[string]bool{}

	for range 2 {
		if _, err := c.SignIn(testContext(t), browse); err != nil {
			t.Fatal(err)
		}

		for _, name := range []string{"state", "code_challenge"} {
			if value := p.authorization().Get(name); seen[value] {
				t.Errorf("the %s was used twice", name)
			} else {
				seen[value] = true
			}
		}
	}
}

// A refused request leaves the sign-in waiting, so the genuine callback after it still succeeds.
func TestSignInRefusesWhatIsNotItsCallback(t *testing.T) {
	for name, tc := range map[string]struct {
		method string
		target func(authorize url.Values) string
		status int
	}{
		"wrong state": {http.MethodGet, func(a url.Values) string {
			return callbackURL(a, url.Values{"state": {"wrong"}, "code": {"injected"}})
		}, http.StatusBadRequest},
		"missing state": {http.MethodGet, func(a url.Values) string {
			return callbackURL(a, url.Values{"code": {"injected"}})
		}, http.StatusBadRequest},
		"error without state": {http.MethodGet, func(a url.Values) string {
			return callbackURL(a, url.Values{"error": {"access_denied"}})
		}, http.StatusBadRequest},
		"post": {http.MethodPost, func(a url.Values) string {
			return callbackURL(a, url.Values{"state": {a.Get("state")}, "code": {"injected"}})
		}, http.StatusMethodNotAllowed},
		"another path": {http.MethodGet, func(a url.Values) string {
			return strings.Replace(a.Get("redirect_uri"), "/callback", "/favicon.ico", 1)
		}, http.StatusNotFound},
		"wrong link": {http.MethodGet, func(a url.Values) string {
			return strings.Replace(a.Get("redirect_uri"), "/callback", "/start/guess", 1)
		}, http.StatusNotFound},
	} {
		t.Run(name, func(t *testing.T) {
			p := newProvider(t)

			_, err := p.client(t).SignIn(testContext(t), func(ctx context.Context, link string) error {
				resp, _, err := get(link, false)
				if err != nil {
					return err
				}

				authorizationURL, err := resp.Location()
				if err != nil {
					return err
				}

				req, err := http.NewRequestWithContext(ctx, tc.method, tc.target(authorizationURL.Query()), nil)
				if err != nil {
					return err
				}

				refused, err := (&http.Transport{DisableKeepAlives: true}).RoundTrip(req)
				if err != nil {
					return err
				}

				_ = refused.Body.Close()

				if refused.StatusCode != tc.status {
					t.Errorf("status %d, want %d", refused.StatusCode, tc.status)
				}

				return browse(ctx, authorizationURL.String())
			})
			if err != nil {
				t.Fatal(err)
			}

			if forms := p.forms(); len(forms) != 1 || forms[0].Get("code") != code {
				t.Error("the code exchanged is not that of the genuine callback, once")
			}
		})
	}
}

func TestSignInRefusesASecondCallback(t *testing.T) {
	p := newProvider(t)

	_, err := p.client(t).SignIn(testContext(t), func(ctx context.Context, link string) error {
		if err := browse(ctx, link); err != nil {
			return err
		}

		// The listener stays until this function returns, so the second callback does reach it.
		authorize := p.authorization()

		resp, _, err := get(callbackURL(authorize, url.Values{
			"state": {authorize.Get("state")}, "code": {"injected"},
		}), false)
		if err != nil {
			return err
		}

		if resp.StatusCode != http.StatusGone {
			t.Errorf("the second callback got status %d", resp.StatusCode)
		}

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	if forms := p.forms(); len(forms) != 1 || forms[0].Get("code") != code {
		t.Error("the code exchanged is not that of the first callback, once")
	}
}

func TestSignInEndsWithTheAnswerOfTheProvider(t *testing.T) {
	for name, tc := range map[string]struct {
		answer url.Values
		denied bool
		code   string
	}{
		"denied":        {url.Values{"error": {"access_denied"}, "error_description": {code}}, true, "access_denied"},
		"unknown error": {url.Values{"error": {code}}, true, ""},
		"error and code": {
			url.Values{"error": {"server_error"}, "code": {code}}, true, "server_error",
		},
		"no code": {url.Values{}, false, ""},
	} {
		t.Run(name, func(t *testing.T) {
			p := newProvider(t)

			var state string

			_, err := p.client(t).SignIn(testContext(t), func(_ context.Context, link string) error {
				authorize, err := authorizeAt(link)
				if err != nil {
					return err
				}

				state = authorize.Get("state")
				tc.answer.Set("state", state)
				_, _, err = get(callbackURL(authorize, tc.answer), false)

				return err
			})

			var authorization *oauth.AuthorizationError
			if err == nil || errors.As(err, &authorization) != tc.denied {
				t.Fatalf("SignIn: %v", err)
			}

			if tc.denied && authorization.Code != tc.code {
				t.Errorf("Code = %q, want %q", authorization.Code, tc.code)
			}

			if len(p.forms()) != 0 {
				t.Error("a code was exchanged")
			}

			checkClean(t, err, append(p.secrets(), state))
		})
	}
}

// Whoever used the link first has the state, so the sign-in cannot be trusted any more.
func TestSignInFailsWhenTheLinkIsUsedTwice(t *testing.T) {
	p := newProvider(t)

	_, err := p.client(t).SignIn(testContext(t), func(ctx context.Context, link string) error {
		if _, err := authorizeAt(link); err != nil {
			return err
		}

		return browse(ctx, link)
	})
	if err == nil || !strings.Contains(err.Error(), "used twice") {
		t.Errorf("SignIn: %v", err)
	}

	if len(p.forms()) != 0 {
		t.Error("a code was exchanged")
	}
}

func TestSignInEndsWithItsContext(t *testing.T) {
	p := newProvider(t)
	ctx, cancel := context.WithCancel(testContext(t))

	var (
		link string
		idle net.Conn
	)

	_, err := p.client(t).SignIn(ctx, func(ctx context.Context, l string) error {
		link = l

		// A browser opens connections ahead of need and leaves them silent.
		var err error
		idle, err = (&net.Dialer{}).DialContext(ctx, "tcp", hostOf(l))

		cancel()

		return err
	})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("SignIn: %v", err)
	}

	defer func() { _ = idle.Close() }()

	checkClosed(t, link)

	// The goroutine of a closed connection ends on its own, a moment after SignIn returns.
	deadline := time.Now().Add(5 * time.Second)

	for {
		stacks := make([]byte, 1<<20)
		stacks = stacks[:runtime.Stack(stacks, true)]

		if !strings.Contains(string(stacks), "oauth.(*callbackHandler)") &&
			!strings.Contains(string(stacks), "net/http.(*conn).serve") {
			return
		}

		if time.Now().After(deadline) {
			t.Fatalf("goroutines are left behind:\n%s", stacks)
		}

		time.Sleep(5 * time.Millisecond)
	}
}

func TestSignInEndsWhenTheBrowserCannotBeOpened(t *testing.T) {
	errOpen := errors.New("no browser")

	var link string

	_, err := newProvider(t).client(t).SignIn(testContext(t), func(_ context.Context, l string) error {
		link = l

		return errOpen
	})
	if !errors.Is(err, errOpen) {
		t.Errorf("SignIn: %v", err)
	}

	checkClosed(t, link)

	var config *oauth.ConfigError
	if _, err := newProvider(t).client(t).SignIn(testContext(t), nil); !errors.As(err, &config) {
		t.Errorf("SignIn without a function: %v", err)
	}
}

func hostOf(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}

	return u.Host
}

func checkClosed(t *testing.T, link string) {
	t.Helper()

	conn, err := (&net.Dialer{}).DialContext(testContext(t), "tcp", hostOf(link))
	if err == nil {
		_ = conn.Close()

		t.Error("the listener is still there")
	}
}
