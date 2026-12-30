package oauth_test

import (
	"bytes"
	"context"
	"encoding/gob"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"

	"go.vipengele.org/httpclient"
	"go.vipengele.org/oauth"
)

func TestRefreshKeepsOrReplacesTheRefreshToken(t *testing.T) {
	for name, tc := range map[string]struct{ issued, want string }{
		"none issued": {"", refreshToken},
		"new one":     {newRefresh, newRefresh},
	} {
		t.Run(name, func(t *testing.T) {
			p := newProvider(t)
			p.setAnswer(respondWith(map[string]any{
				"access_token": accessToken, "token_type": "bearer", "refresh_token": tc.issued,
			}))

			got, err := p.client(t).Refresh(testContext(t), refreshToken)
			if err != nil {
				t.Fatal(err)
			}

			if got != (oauth.Tokens{AccessToken: accessToken, RefreshToken: tc.want}) {
				t.Error("the tokens are not as expected")
			}

			if form := p.forms()[0]; form.Get("refresh_token") != refreshToken {
				t.Error("the refresh token was not sent")
			}
		})
	}
}

// Each answer below quotes secrets, as does the error of net/http for a malformed one.
func TestAFailedTokenRequestIsTypedAndHoldsNoSecret(t *testing.T) {
	records := captureLogs(t)
	quoting := code + " " + refreshToken + " " + accessToken

	raw := func(answer string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				return
			}

			_, _ = conn.Write([]byte(answer))
			_ = conn.Close()
		}
	}
	with := func(field string, value any) http.HandlerFunc {
		answer := map[string]any{"access_token": accessToken, "token_type": "Bearer", "expires_in": 60}
		answer[field] = value

		return respondWith(answer)
	}

	for name, tc := range map[string]struct {
		answer  http.HandlerFunc
		refused bool
		status  int
		code    string
	}{
		"invalid grant": {refuseWith("invalid_grant"), true, 400, "invalid_grant"},
		"unknown code":  {refuseWith(code), true, 400, ""},
		"unavailable": {func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, quoting, http.StatusServiceUnavailable)
		}, false, 503, ""},
		"redirect": {func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
		}, false, 307, ""},
		"malformed status":   {raw("HTTP/1.1 " + quoting + "\r\n\r\n"), false, 0, ""},
		"malformed header":   {raw("HTTP/1.1 200 OK\r\n" + quoting + "\r\n\r\n"), false, 0, ""},
		"truncated body":     {raw("HTTP/1.1 200 OK\r\nContent-Length: 999\r\n\r\n" + quoting), false, 200, ""},
		"not json":           {raw("HTTP/1.1 200 OK\r\n\r\n" + quoting), false, 200, ""},
		"too large":          {with("extra", strings.Repeat(code, 1<<18)), false, 200, ""},
		"no access token":    {with("access_token", ""), false, 200, ""},
		"unsendable token":   {with("access_token", accessToken+"\n"), false, 200, ""},
		"unsendable id":      {with("id_token", accessToken+" "), false, 200, ""},
		"another token type": {with("token_type", quoting), false, 200, ""},
		"null expiry":        {with("expires_in", nil), false, 200, ""},
		"text expiry":        {with("expires_in", quoting), false, 200, ""},
		"negative expiry":    {with("expires_in", -1), false, 200, ""},
	} {
		t.Run(name, func(t *testing.T) {
			p := newProvider(t)
			p.setAnswer(tc.answer)
			c := p.client(t)

			_, signInErr := c.SignIn(testContext(t), browse)
			_, refreshErr := c.Refresh(testContext(t), refreshToken)

			for call, err := range map[string]error{"SignIn": signInErr, "Refresh": refreshErr} {
				var (
					refused  *httpclient.TokenRefusedError
					endpoint *httpclient.TokenEndpointError
				)

				switch {
				case tc.refused:
					if !errors.As(err, &refused) || refused.StatusCode != tc.status || refused.Code != tc.code {
						t.Errorf("%s: %v", call, err)
					}
				case !errors.As(err, &endpoint) || endpoint.StatusCode != tc.status:
					t.Errorf("%s: %v", call, err)
				}

				checkClean(t, err, p.secrets())
			}
		})
	}

	if got := records.String(); got != "" {
		t.Errorf("the package logged %q", got)
	}
}

func TestAnEndpointOutOfReachIsNotARefusal(t *testing.T) {
	p := newProvider(t)
	c := p.client(t)

	ended, cancel := context.WithCancel(testContext(t))
	cancel()

	var endpoint *httpclient.TokenEndpointError

	_, err := c.Refresh(ended, refreshToken)
	if !errors.As(err, &endpoint) || !errors.Is(err, context.Canceled) {
		t.Errorf("Refresh under an ended context: %v", err)
	}

	p.Close()

	_, err = c.Refresh(testContext(t), refreshToken)
	if !errors.As(err, &endpoint) || endpoint.StatusCode != 0 {
		t.Errorf("Refresh: %v", err)
	}

	err = c.Revoke(testContext(t), refreshToken)
	if !errors.As(err, &endpoint) || endpoint.Endpoint != p.URL+"/revoke" {
		t.Errorf("Revoke: %v", err)
	}

	checkClean(t, err, p.secrets())
}

func TestARequestEndedWithACauseMatchesItsContext(t *testing.T) {
	p := newProvider(t)
	ctx, cancel := context.WithCancelCause(testContext(t))
	answered := make(chan struct{})

	p.setAnswer(func(http.ResponseWriter, *http.Request) {
		cancel(errors.New("the person closed the window"))
		<-answered
	})
	// Cleanups run last first, so this frees the handler before the provider's server closes.
	t.Cleanup(func() { close(answered) })

	_, err := p.client(t).Refresh(ctx, refreshToken)

	var endpoint *httpclient.TokenEndpointError
	if !errors.As(err, &endpoint) || !errors.Is(err, context.Canceled) {
		t.Errorf("Refresh: %v", err)
	}
}

// cancelOnAnswer cancels a context once the status and headers of an answer have arrived.
type cancelOnAnswer context.CancelFunc

func (cancel cancelOnAnswer) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := http.DefaultTransport.RoundTrip(req)
	cancel()

	return resp, err
}

func TestARefusalWhoseBodyTheContextEndsIsNotARefusal(t *testing.T) {
	p := newProvider(t)
	p.setAnswer(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
	})

	assertEnded := func(what string, err error) {
		t.Helper()

		var endpoint *httpclient.TokenEndpointError
		if !errors.As(err, &endpoint) || endpoint.StatusCode != http.StatusBadRequest || !errors.Is(err, context.Canceled) {
			t.Errorf("%s: %v", what, err)
		}
	}

	ctx, cancel := context.WithCancel(testContext(t))
	defer cancel()

	_, err := p.client(t, oauth.WithTransport(cancelOnAnswer(cancel))).Refresh(ctx, refreshToken)
	assertEnded("Refresh", err)

	ctx, cancel = context.WithCancel(testContext(t))
	defer cancel()

	source := newSource(t, p.client(t, oauth.WithTransport(cancelOnAnswer(cancel))),
		oauth.WithOnRefused(func(context.Context, *httpclient.TokenRefusedError) { t.Error("there is no refusal") }))

	_, err = source.Token(ctx)
	assertEnded("Token", err)
}

func TestRevoke(t *testing.T) {
	p := newProvider(t)
	c := p.client(t)

	if err := c.Revoke(testContext(t), refreshToken); err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(p.revoked, []string{refreshToken}) {
		t.Error("the token was not revoked")
	}

	err := c.Revoke(testContext(t), newRefresh)

	var refused *httpclient.TokenRefusedError
	if !errors.As(err, &refused) {
		t.Errorf("Revoke of an unknown token: %v", err)
	}

	checkClean(t, err, p.secrets())

	cfg := p.config()
	cfg.RevocationURL = ""

	c, err = oauth.New(cfg)
	if err != nil {
		t.Fatal(err)
	}

	var config *oauth.ConfigError
	if err := c.Revoke(testContext(t), refreshToken); !errors.As(err, &config) {
		t.Errorf("Revoke without an endpoint: %v", err)
	}
}

func TestNewRefusesABadConfig(t *testing.T) {
	valid := oauth.Config{
		AuthorizationURL: "https://provider.example/authorize",
		TokenURL:         "https://provider.example/token",
		ClientID:         "client-id",
	}
	if _, err := oauth.New(valid); err != nil {
		t.Fatal(err)
	}

	for name, tc := range map[string]struct {
		field  string
		change func(*oauth.Config)
		opt    oauth.Option
	}{
		"no authorization": {"AuthorizationURL", func(c *oauth.Config) { c.AuthorizationURL = "" }, nil},
		"relative":         {"TokenURL", func(c *oauth.Config) { c.TokenURL = "/token" }, nil},
		"plain http":       {"TokenURL", func(c *oauth.Config) { c.TokenURL = "http://provider.example/token" }, nil},
		"userinfo":         {"RevocationURL", func(c *oauth.Config) { c.RevocationURL = "https://u:p@provider.example" }, nil},
		"no client":        {"ClientID", func(c *oauth.Config) { c.ClientID = "" }, nil},
		"joined scopes":    {"Scopes", func(c *oauth.Config) { c.Scopes = []string{"a b"} }, nil},
		"own state":        {"AuthParams", func(c *oauth.Config) { c.AuthParams = map[string]string{"state": "x"} }, nil},
		"nil transport":    {"Transport", func(*oauth.Config) {}, oauth.WithTransport(nil)},
		"nil clock":        {"Clock", func(*oauth.Config) {}, oauth.WithClock(nil)},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := valid
			tc.change(&cfg)

			var opts []oauth.Option
			if tc.opt != nil {
				opts = append(opts, tc.opt)
			}

			_, err := oauth.New(cfg, opts...)

			var config *oauth.ConfigError
			if !errors.As(err, &config) || config.Field != tc.field {
				t.Errorf("New: %v, want a ConfigError for %s", err, tc.field)
			}
		})
	}
}

func TestFormattingHoldsNoSecret(t *testing.T) {
	c := newProvider(t).client(t)

	source, err := c.TokenSource(refreshToken)
	if err != nil {
		t.Fatal(err)
	}

	tokens := oauth.Tokens{AccessToken: accessToken, RefreshToken: refreshToken, IDToken: "s3cret-id"}

	holder := struct{ Client oauth.Client }{*c}

	var logged strings.Builder
	slog.New(slog.NewJSONHandler(&logged, nil)).Info("m", "tokens", tokens, "client", c, "source", source,
		"value", *c, "holder", holder, "session", struct{ Tokens oauth.Tokens }{tokens})

	text := logged.String() + fmt.Sprintf("%v %+v %#v %v %+v %#v %v %+v %#v",
		tokens, tokens, &tokens, c, c, c, source, source, source)
	text += fmt.Sprintf("%v %+v %#v %v %+v %#v", *c, *c, *c, holder, holder, holder)

	var encoded bytes.Buffer
	for _, v := range []any{tokens, struct{ Tokens oauth.Tokens }{tokens}} {
		if err := gob.NewEncoder(&encoded).Encode(v); err != nil {
			t.Fatal(err)
		}
	}

	text += encoded.String()
	if strings.Contains(text, "s3cret") {
		t.Errorf("a secret is in %s", text)
	}
}
