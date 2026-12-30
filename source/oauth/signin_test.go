package oauth_test

import (
	"context"
	"errors"
	"fmt"
	"io"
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

	var (
		given, page string
		shown       *http.Response
	)

	got, err := c.SignIn(testContext(t), func(_ context.Context, authorizationURL string) error {
		var err error

		given = authorizationURL
		shown, page, err = get(authorizationURL, true)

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

	for name, want := range map[string]string{"Cache-Control": "no-store", "Referrer-Policy": "no-referrer"} {
		if got := shown.Header.Get(name); got != want {
			t.Errorf("the page has %s %q, want %q", name, got, want)
		}
	}

	if !strings.HasPrefix(given, p.URL+"/authorize?") {
		t.Errorf("open was given %q, want the authorization URL", given)
	}

	// What open is given can become a process argument, which other accounts can read.
	for _, secret := range []string{clientSecret, p.forms()[0].Get("code_verifier")} {
		if secret == "" || strings.Contains(given, secret) {
			t.Errorf("open was given %q, which holds the secret %q", given, secret)
		}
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

	checkClosed(t, authorize.Get("redirect_uri"))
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

func TestSignInWithoutScopesSendsNone(t *testing.T) {
	p := newProvider(t)
	cfg := p.config()
	cfg.Scopes = nil

	c, err := oauth.New(cfg, oauth.WithClientSecret(clientSecret))
	if err != nil {
		t.Fatal(err)
	}

	if _, err := c.SignIn(testContext(t), browse); err != nil {
		t.Fatal(err)
	}

	if p.authorization().Has("scope") {
		t.Error("the authorization request has a scope")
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
	} {
		t.Run(name, func(t *testing.T) {
			p := newProvider(t)

			_, err := p.client(t).SignIn(testContext(t), func(ctx context.Context, authorizationURL string) error {
				authorize, err := parametersOf(authorizationURL)
				if err != nil {
					return err
				}

				req, err := http.NewRequestWithContext(ctx, tc.method, tc.target(authorize), nil)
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

				return browse(ctx, authorizationURL)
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

	_, err := p.client(t).SignIn(testContext(t), func(ctx context.Context, authorizationURL string) error {
		if err := browse(ctx, authorizationURL); err != nil {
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

			_, err := p.client(t).SignIn(testContext(t), func(_ context.Context, authorizationURL string) error {
				authorize, err := parametersOf(authorizationURL)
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

func TestSignInEndsWithItsContext(t *testing.T) {
	p := newProvider(t)
	ctx, cancel := context.WithCancel(testContext(t))

	var (
		redirectURI string
		idle        net.Conn
	)

	_, err := p.client(t).SignIn(ctx, func(ctx context.Context, authorizationURL string) error {
		authorize, err := parametersOf(authorizationURL)
		if err != nil {
			return err
		}

		redirectURI = authorize.Get("redirect_uri")

		// A browser opens connections ahead of need and leaves them silent.
		idle, err = (&net.Dialer{}).DialContext(ctx, "tcp", hostOf(redirectURI))

		cancel()

		return err
	})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("SignIn: %v", err)
	}

	if idle == nil {
		t.Fatal("no connection was opened")
	}

	defer func() { _ = idle.Close() }()

	checkClosed(t, redirectURI)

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

// A browser sends the callback the cookies of every application on 127.0.0.1.
func TestSignInTakesACallbackWithLargeCookies(t *testing.T) {
	_, err := newProvider(t).client(t).SignIn(testContext(t), func(ctx context.Context, authorizationURL string) error {
		redirect, _, err := get(authorizationURL, false)
		if err != nil {
			return err
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, redirect.Header.Get("Location"), nil)
		if err != nil {
			return err
		}

		req.Header.Set("Cookie", "session="+strings.Repeat("a", 32<<10))

		resp, err := (&http.Transport{DisableKeepAlives: true}).RoundTrip(req)
		if err != nil {
			return err
		}

		_ = resp.Body.Close()

		// An error ends the sign-in at once, which would otherwise wait for a callback that was refused.
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("the callback got status %d", resp.StatusCode)
		}

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSignInClosesASilentConnectionAndGoesOn(t *testing.T) {
	c := newProvider(t).client(t)
	oauth.SetCallbackConnTimeout(c, 500*time.Millisecond)

	_, err := c.SignIn(testContext(t), func(ctx context.Context, authorizationURL string) error {
		authorize, err := parametersOf(authorizationURL)
		if err != nil {
			return err
		}

		silent, err := (&net.Dialer{}).DialContext(ctx, "tcp", hostOf(authorize.Get("redirect_uri")))
		if err != nil {
			return err
		}

		defer func() { _ = silent.Close() }()

		if err := silent.SetReadDeadline(time.Now().Add(4 * time.Second)); err != nil {
			return err
		}

		// The read ends without an error only when the server closes the connection.
		if _, err := io.ReadAll(silent); err != nil {
			t.Errorf("the silent connection was not closed: %v", err)
		}

		return browse(ctx, authorizationURL)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSignInEndsWhenTheBrowserCannotBeOpened(t *testing.T) {
	errOpen := errors.New("no browser")

	var redirectURI string

	_, err := newProvider(t).client(t).SignIn(testContext(t), func(_ context.Context, authorizationURL string) error {
		authorize, err := parametersOf(authorizationURL)
		if err != nil {
			return err
		}

		redirectURI = authorize.Get("redirect_uri")

		return errOpen
	})
	if !errors.Is(err, errOpen) {
		t.Errorf("SignIn: %v", err)
	}

	checkClosed(t, redirectURI)

	var config *oauth.ConfigError
	if _, err := newProvider(t).client(t).SignIn(testContext(t), nil); !errors.As(err, &config) {
		t.Errorf("SignIn without a function: %v", err)
	}
}

func TestSignInMatchesItsContextWhenOpeningFailsAsItEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(testContext(t))
	errOpen := errors.New("signal: killed")

	_, err := newProvider(t).client(t).SignIn(ctx, func(context.Context, string) error {
		cancel()

		return errOpen
	})
	if !errors.Is(err, context.Canceled) || !errors.Is(err, errOpen) {
		t.Errorf("SignIn: %v", err)
	}
}

func hostOf(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}

	return u.Host
}

func checkClosed(t *testing.T, redirectURI string) {
	t.Helper()

	conn, err := (&net.Dialer{}).DialContext(testContext(t), "tcp", hostOf(redirectURI))
	if err == nil {
		_ = conn.Close()

		t.Error("the listener is still there")
	}
}
