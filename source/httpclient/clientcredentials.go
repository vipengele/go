package httpclient

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	"go.vipengele.org/commons/clock"
)

// maxTokenResponseBytes caps the body of a token endpoint's response a client-credentials
// TokenSource reads.
const maxTokenResponseBytes = 1 << 20

// A ClientAuthStyle is where a client-credentials TokenSource puts the client's credentials.
type ClientAuthStyle int

const (
	// AuthBasic sends the credentials in an Authorization header with the Basic scheme, the client
	// id and secret each form-urlencoded first (RFC 6749, section 2.3.1). It is the default.
	AuthBasic ClientAuthStyle = iota

	// AuthBody sends the credentials as the client_id and client_secret fields of the form.
	AuthBody
)

// clientCredentialsConfig holds the settings ClientCredentialsOptions change.
type clientCredentialsConfig struct {
	scopes    []string
	style     ClientAuthStyle
	transport Transport
	clock     clock.Clock
	errs      []error
}

// A ClientCredentialsOption adjusts a client-credentials TokenSource.
type ClientCredentialsOption func(*clientCredentialsConfig)

// WithClientCredentialsScopes sets the scopes the token is requested for, sent space-separated as
// the scope field. Without it no scope field is sent. An empty scope or one holding a space is a
// *ConfigError.
func WithClientCredentialsScopes(scopes ...string) ClientCredentialsOption {
	return func(cfg *clientCredentialsConfig) {
		for _, s := range scopes {
			if s == "" || strings.ContainsAny(s, " \t\r\n") {
				cfg.errs = append(cfg.errs, &ConfigError{Field: "Scopes", Reason: "a scope is empty or holds a space"})

				return
			}
		}

		cfg.scopes = append([]string(nil), scopes...)
	}
}

// WithClientCredentialsAuthStyle sets where the client's credentials are sent, AuthBasic by
// default. A style other than AuthBasic or AuthBody is a *ConfigError.
func WithClientCredentialsAuthStyle(style ClientAuthStyle) ClientCredentialsOption {
	return func(cfg *clientCredentialsConfig) {
		if style != AuthBasic && style != AuthBody {
			cfg.errs = append(cfg.errs, &ConfigError{Field: "AuthStyle", Reason: "is neither AuthBasic nor AuthBody"})

			return
		}

		cfg.style = style
	}
}

// WithClientCredentialsTransport sets the Transport the token request is sent through. The
// default is an Engine of its own that follows no redirect: every 3xx comes back unfollowed and
// Token reports it as an unexpected status. A nil t is a *ConfigError.
//
// The token request has no GetBody, so no Transport replays its body, which can hold the client
// secret, on a 307 or 308: net/http returns the redirect unfollowed, and Token reports it as an
// unexpected status. An Engine over a caller's *http.Client still follows other redirects under
// that client's CheckRedirect, so the client sets CheckRedirect to RedirectPolicy{}.CheckRedirect.
// An Engine from NewEngineWithRedirects follows them under its rule, so the rule ends by calling
// RedirectPolicy{}.CheckRedirect, or returns http.ErrUseLastResponse for every redirect. Otherwise
// the client secret in the Authorization header can reach another host.
func WithClientCredentialsTransport(t Transport) ClientCredentialsOption {
	return func(cfg *clientCredentialsConfig) {
		if t == nil {
			cfg.errs = append(cfg.errs, &ConfigError{Field: "Transport", Reason: "is nil"})

			return
		}

		cfg.transport = t
	}
}

// WithClientCredentialsClock sets the clock a token's expiry is computed on. The default is
// clock.System(). A nil c is a *ConfigError.
func WithClientCredentialsClock(c clock.Clock) ClientCredentialsOption {
	return func(cfg *clientCredentialsConfig) {
		if c == nil {
			cfg.errs = append(cfg.errs, &ConfigError{Field: "Clock", Reason: "is nil"})

			return
		}

		cfg.clock = c
	}
}

// ClientCredentials returns a TokenSource that obtains a token from endpoint with the OAuth2
// client credentials grant (RFC 6749, section 4.4), authenticating as clientID with clientSecret.
//
// Each call of Token POSTs a form of grant_type=client_credentials, and scope when scopes are set,
// with the request's context, through the source's own Transport: the token request goes through
// no Client's chain, so it never meets an auth Filter and inherits no retry or breaker. The default
// Transport follows no redirect: every 3xx comes back unfollowed and is an unexpected status. A
// redirect never replays the token request's body under any Transport: a 307 or 308 comes back
// unfollowed. A caller's *http.Client under the Transport sets CheckRedirect to
// RedirectPolicy{}.CheckRedirect, and the rule of an Engine from NewEngineWithRedirects ends by
// calling it or returns http.ErrUseLastResponse for every redirect. The response body is read, under a cap of 1 MiB, only for a 2xx,
// 400 or 401, and always closed; any other status closes it unread.
//
// A 2xx response holding a JSON access_token with token_type Bearer, in any case, gives the Token;
// its Expiry is the clock's time at the response plus expires_in seconds, and zero when expires_in
// is absent. A 400 or 401 is a *TokenRefusedError carrying the OAuth error code of the body when
// it is one of the codes of RFC 6749, section 5.2: invalid_request, invalid_client, invalid_grant,
// unauthorized_client, unsupported_grant_type or invalid_scope. Anything else is a
// *TokenEndpointError: a transport error or a Transport returning no response (StatusCode 0),
// another status, a body that cannot be read, a body over the cap, a body that is not a token
// response, a missing access_token, an access_token holding a space or a control character, a
// token_type other than Bearer, and an expires_in that is null or not a positive whole number of
// seconds. The cause of a transport error or a failed
// body read is a fixed text that keeps only the cause's Timeout() and its match of
// context.DeadlineExceeded or context.Canceled, since its own text can quote a header or
// the response. No error carries the client secret, the Authorization header, the request or
// response body or a token; each names the endpoint.
//
// It returns a *ConfigError for an endpoint that is not an absolute http or https URL with a host
// or that carries userinfo, for an empty clientID, and for an option refusing its value.
func ClientCredentials(endpoint, clientID, clientSecret string, opts ...ClientCredentialsOption) (TokenSource, error) {
	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, &ConfigError{Field: "Endpoint", Reason: "is not an absolute http or https URL"}
	}

	if u.User != nil {
		return nil, &ConfigError{Field: "Endpoint", Reason: "carries userinfo"}
	}

	if clientID == "" {
		return nil, &ConfigError{Field: "ClientID", Reason: "is empty"}
	}

	cfg := clientCredentialsConfig{style: AuthBasic}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	if len(cfg.errs) > 0 {
		return nil, cfg.errs[0]
	}

	if cfg.transport == nil {
		cfg.transport = NewClientEngine(&http.Client{
			Transport: defaultTransport(),
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		})
	}

	if cfg.clock == nil {
		cfg.clock = clock.System()
	}

	return &clientCredentials{
		endpoint: u.String(),
		id:       clientID,
		secret:   clientSecret,
		cfg:      cfg,
	}, nil
}

// clientCredentials is the TokenSource ClientCredentials returns.
type clientCredentials struct {
	endpoint string
	id       string
	secret   string
	cfg      clientCredentialsConfig
}

// tokenResponse is the part of a token endpoint's successful answer the source reads. ExpiresIn is
// kept raw so that a null is told apart from an absent field, which decoding into a json.Number
// leaves equal.
type tokenResponse struct {
	AccessToken string          `json:"access_token"`
	TokenType   string          `json:"token_type"`
	ExpiresIn   json.RawMessage `json:"expires_in"`
}

// Token requests a token from the endpoint.
func (c *clientCredentials) Token(ctx context.Context) (Token, error) {
	form := url.Values{"grant_type": {"client_credentials"}}
	if len(c.cfg.scopes) > 0 {
		form.Set("scope", strings.Join(c.cfg.scopes, " "))
	}

	if c.cfg.style == AuthBody {
		form.Set("client_id", c.id)
		form.Set("client_secret", c.secret)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return Token{}, c.failed(0, errors.New("the token request could not be built"))
	}

	// Without GetBody no Transport can replay the form, which can hold the client secret, on a 307
	// or 308: net/http returns the redirect unfollowed.
	req.GetBody = nil

	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	if c.cfg.style == AuthBasic {
		credentials := url.QueryEscape(c.id) + ":" + url.QueryEscape(c.secret)
		req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(credentials)))
	}

	resp, err := c.cfg.transport.RoundTrip(req)
	if err == nil && resp == nil {
		return Token{}, c.failed(0, errNilResponse())
	}

	if resp != nil && resp.Body == nil {
		resp.Body = http.NoBody
	}

	if err != nil {
		if resp != nil {
			closeQuietly(resp.Body)
		}

		return Token{}, c.failed(0, transportCause(err))
	}

	now := c.cfg.clock.Now()

	defer closeQuietly(resp.Body)

	// The status is classified before the body is read: the body of any other status, a 101's
	// upgraded connection among them, can block a read until it is closed.
	refused := resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnauthorized
	if !refused && (resp.StatusCode < 200 || resp.StatusCode > 299) {
		return Token{}, c.failed(resp.StatusCode, errors.New("the token endpoint answered an unexpected status"))
	}

	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxTokenResponseBytes+1))
	tooLarge := len(body) > maxTokenResponseBytes

	switch {
	case refused:
		code := ""
		if readErr == nil && !tooLarge {
			code = oauthErrorCode(body)
		}

		return Token{}, &TokenRefusedError{Endpoint: c.endpoint, StatusCode: resp.StatusCode, Code: code}
	case readErr != nil:
		return Token{}, c.failed(resp.StatusCode, replaceCause(readErr, "the token response body could not be read"))
	case tooLarge:
		return Token{}, c.failed(resp.StatusCode, &ResponseTooLargeError{Limit: maxTokenResponseBytes})
	}

	return c.token(resp.StatusCode, body, now)
}

// token returns the Token a 2xx body of status holds, its expiry counted from now.
func (c *clientCredentials) token(status int, body []byte, now time.Time) (Token, error) {
	var tr tokenResponse

	// The decoder's error is not kept: its text can quote a value of the body, such as a token.
	if err := json.Unmarshal(body, &tr); err != nil {
		return Token{}, c.failed(status, errors.New("the response is not a JSON token response"))
	}

	if tr.AccessToken == "" {
		return Token{}, c.failed(status, errors.New("the response carries no access_token"))
	}

	for i := range len(tr.AccessToken) {
		if b := tr.AccessToken[i]; b <= 0x20 || b == 0x7f {
			return Token{}, c.failed(status, errors.New("the response's access_token is not a valid bearer credential"))
		}
	}

	if !strings.EqualFold(tr.TokenType, "bearer") {
		return Token{}, c.failed(status, errors.New("the response's token_type is not Bearer"))
	}

	t := Token{AccessToken: tr.AccessToken}

	if tr.ExpiresIn != nil {
		var expiresIn json.Number

		// A number or a numeric string decodes into a json.Number; a null leaves it empty, which
		// Int64 refuses.
		err := json.Unmarshal(tr.ExpiresIn, &expiresIn)

		seconds, intErr := expiresIn.Int64()
		if err != nil || intErr != nil || seconds <= 0 || seconds > math.MaxInt64/int64(time.Second) {
			return Token{}, c.failed(status, errors.New("the response's expires_in is not a positive whole number of seconds"))
		}

		t.Expiry = now.Add(time.Duration(seconds) * time.Second)
	}

	return t, nil
}

// failed returns the *TokenEndpointError of status and cause.
func (c *clientCredentials) failed(status int, cause error) error {
	return &TokenEndpointError{Endpoint: c.endpoint, StatusCode: status, Err: cause}
}

// transportCause returns a fixed error in place of a Transport's error, keeping only its Timeout()
// and its match of a context's end: the error's text can quote a request header or what the
// server sent, none of which a redaction by pattern is sure to catch.
func transportCause(err error) error {
	return replaceCause(err, "the token request failed")
}

// oauthErrorCode returns the error field of a JSON OAuth error body when it is one of the codes of
// RFC 6749, section 5.2, and "" otherwise, so a body cannot put text of its own into an error.
func oauthErrorCode(body []byte) string {
	var answer struct {
		Error string `json:"error"`
	}

	if json.Unmarshal(body, &answer) != nil {
		return ""
	}

	switch answer.Error {
	case "invalid_request", "invalid_client", "invalid_grant", "unauthorized_client", "unsupported_grant_type", "invalid_scope":
		return answer.Error
	}

	return ""
}
