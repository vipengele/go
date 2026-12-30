package oauth_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"go.vipengele.org/commons/clock/clocktest"
	"go.vipengele.org/httpclient"
	"go.vipengele.org/oauth"
)

func newSource(t *testing.T, c *oauth.Client, opts ...oauth.SourceOption) *oauth.Source {
	t.Helper()

	s, err := c.TokenSource(refreshToken, opts...)
	if err != nil {
		t.Fatal(err)
	}

	return s
}

func TestSourceHandsOutTheChosenToken(t *testing.T) {
	p := newProvider(t)
	now := time.Unix(1000, 0)
	c := p.client(t, oauth.WithClock(clocktest.New(now)))

	for name, tc := range map[string]struct {
		opts []oauth.SourceOption
		want httpclient.Token
	}{
		"access token": {nil, httpclient.Token{AccessToken: accessToken, Expiry: now.Add(time.Hour)}},
		"id token": {[]oauth.SourceOption{oauth.WithIDToken()}, httpclient.Token{
			AccessToken: idToken(time.Unix(2000000000, 0)), Expiry: time.Unix(2000000000, 0),
		}},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := newSource(t, c, tc.opts...).Token(testContext(t))
			if err != nil {
				t.Fatal(err)
			}

			if got != tc.want {
				t.Errorf("got a token that expires at %v, want %v", got.Expiry, tc.want.Expiry)
			}
		})
	}
}

func TestSourceTakesAnIDTokenExpiryUpToTheYear9999(t *testing.T) {
	const last = 253402300799

	for exp, usable := range map[int64]bool{-1: false, 0: false, 1: true, last: true, last + 1: false} {
		p := newProvider(t)
		p.setAnswer(respondWith(map[string]any{
			"access_token": accessToken, "token_type": "Bearer", "id_token": idToken(time.Unix(exp, 0)),
		}))

		got, err := newSource(t, p.client(t), oauth.WithIDToken()).Token(testContext(t))
		if usable != (err == nil) || usable && !got.Expiry.Equal(time.Unix(exp, 0)) {
			t.Errorf("Token with the expiry %d = one that expires at %v, %v, want it usable: %t", exp, got.Expiry, err, usable)
		}
	}
}

// The new refresh token replaces the old one even when the answer that carries it is unusable: a
// provider that replaces refresh tokens has ended the old one.
func TestSourceReplacesTheRefreshToken(t *testing.T) {
	for name, idTokenIssued := range map[string]any{"usable": idToken(time.Unix(2000000000, 0)), "unusable": 7, "not a jwt": "a.b.c", "none": ""} {
		t.Run(name, func(t *testing.T) {
			p := newProvider(t)
			p.setAnswer(respondWith(map[string]any{
				"access_token": accessToken, "token_type": "Bearer",
				"refresh_token": newRefresh, "id_token": idTokenIssued,
			}))

			var told []string

			s := newSource(t, p.client(t), oauth.WithIDToken(),
				oauth.WithOnRefreshToken(func(_ context.Context, token string) { told = append(told, token) }))

			for range 2 {
				_, err := s.Token(testContext(t))

				var endpoint *httpclient.TokenEndpointError
				if usable := name == "usable"; usable != (err == nil) || !usable && !errors.As(err, &endpoint) {
					t.Fatalf("Token: %v", err)
				}

				checkClean(t, err, p.secrets())
			}

			if !slices.Equal(told, []string{newRefresh}) {
				t.Errorf("the callback was called %d times", len(told))
			}

			forms := p.forms()
			if forms[0].Get("refresh_token") != refreshToken || forms[1].Get("refresh_token") != newRefresh {
				t.Error("the second call did not use the new refresh token")
			}
		})
	}
}

func TestSourceTellsOfARefusalOnly(t *testing.T) {
	p := newProvider(t)

	var told []string

	s := newSource(t, p.client(t),
		oauth.WithOnRefreshToken(func(context.Context, string) { t.Error("there is no new refresh token") }),
		oauth.WithOnRefused(func(_ context.Context, err *httpclient.TokenRefusedError) { told = append(told, err.Code) }))

	p.setAnswer(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) })

	if _, err := s.Token(testContext(t)); err == nil || len(told) != 0 {
		t.Errorf("Token: %v, with %d refusals told", err, len(told))
	}

	p.setAnswer(refuseWith("invalid_grant"))

	var refused *httpclient.TokenRefusedError
	if _, err := s.Token(testContext(t)); !errors.As(err, &refused) || !slices.Equal(told, []string{"invalid_grant"}) {
		t.Errorf("Token: %v, with the refusals %v told", err, told)
	}
}

// A call that ends while another holds the refresh token never sends it, and Stop waits for the call
// that does, its callback included.
func TestSourceUsesTheRefreshTokenOnceAtATimeAndStops(t *testing.T) {
	p := newProvider(t)
	arrived, release := make(chan struct{}), make(chan struct{})

	p.setAnswer(func(w http.ResponseWriter, _ *http.Request) {
		close(arrived)
		<-release
		respond(w, map[string]any{"access_token": accessToken, "token_type": "Bearer", "refresh_token": newRefresh})
	})

	stored := false
	s := newSource(t, p.client(t), oauth.WithOnRefreshToken(func(ctx context.Context, _ string) {
		_, bounded := ctx.Deadline()
		stored = bounded && ctx.Err() == nil
	}))

	first := make(chan error, 1)
	ctx := testContext(t)

	go func() {
		_, err := s.Token(ctx)
		first <- err
	}()

	<-arrived

	short, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()

	var endpoint *httpclient.TokenEndpointError
	if _, err := s.Token(short); !errors.As(err, &endpoint) || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a second Token: %v", err)
	}

	if err := s.Stop(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Stop returned %v during a call", err)
	}

	if _, err := s.Token(ctx); !errors.As(err, &endpoint) || !errors.Is(err, oauth.ErrStopped) {
		t.Errorf("Token after Stop, during a call: %v", err)
	}

	close(release)

	if err := s.Stop(ctx); err != nil {
		t.Fatal(err)
	}

	if err := s.Stop(ctx); err != nil {
		t.Errorf("a second Stop: %v", err)
	}

	if !stored {
		t.Error("Stop returned before the new refresh token was stored")
	}

	if err := <-first; err != nil {
		t.Errorf("the running call failed: %v", err)
	}

	if _, err := s.Token(ctx); !errors.Is(err, oauth.ErrStopped) {
		t.Errorf("Token after Stop: %v", err)
	}

	if n := len(p.forms()); n != 1 {
		t.Errorf("the endpoint was called %d times", n)
	}
}

func TestSourceServesTheAuthFilter(t *testing.T) {
	p := newProvider(t)

	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+accessToken {
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	defer api.Close()

	auth, err := httpclient.OAuth2(newSource(t, p.client(t)))
	if err != nil {
		t.Fatal(err)
	}

	client, err := httpclient.New(httpclient.WithBaseURL(api.URL), httpclient.WithFilter(auth))
	if err != nil {
		t.Fatal(err)
	}

	for range 2 {
		if _, err := client.Get("/").Text(testContext(t)); err != nil {
			t.Fatal(err)
		}
	}

	if n := len(p.forms()); n != 1 {
		t.Errorf("the token was renewed %d times", n)
	}
}

func TestTokenSourceRefusesABadSetting(t *testing.T) {
	c := newProvider(t).client(t)

	for name, tc := range map[string]struct {
		token string
		opts  []oauth.SourceOption
	}{
		"no refresh token":   {"", nil},
		"nil OnRefreshToken": {refreshToken, []oauth.SourceOption{oauth.WithOnRefreshToken(nil)}},
		"nil OnRefused":      {refreshToken, []oauth.SourceOption{oauth.WithOnRefused(nil)}},
	} {
		var config *oauth.ConfigError
		if _, err := c.TokenSource(tc.token, tc.opts...); !errors.As(err, &config) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
