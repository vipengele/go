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

// maxOAuthErrorCodeLength is the longest OAuth error code a TokenRefusedError carries.
const maxOAuthErrorCodeLength = 64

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
// default is an Engine of its own, NewEngine(RedirectPolicy{}). A nil t is a *ConfigError.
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
// no Client's chain, so it never meets an auth Filter and inherits no retry or breaker. The
// response body is read under a cap of 1 MiB and always closed.
//
// A 2xx response holding a JSON access_token with token_type Bearer, in any case, gives the Token;
// its Expiry is the clock's time at the response plus expires_in seconds, and zero when expires_in
// is absent. A 400 or 401 is a *TokenRefusedError carrying the OAuth error code of the body when
// it is a short token of letters, digits, '_', '.' and '-'. Anything else is a
// *TokenEndpointError: a transport error (StatusCode 0, its cause without the *url.Error around
// it, so errors.Is still matches a context's end), another status, a body over the cap, a body
// that is not a token response, a missing access_token, a token_type other than Bearer, and an
// expires_in that is not a positive whole number of seconds. No error carries the client secret,
// the Authorization header, the request or response body or a token; the endpoint is named by
// its scheme, host and path.
//
// It returns a *ConfigError for an endpoint that is not an absolute http or https URL with a host,
// for an empty clientID, and for an option refusing its value.
func ClientCredentials(endpoint, clientID, clientSecret string, opts ...ClientCredentialsOption) (TokenSource, error) {
	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, &ConfigError{Field: "Endpoint", Reason: "is not an absolute http or https URL"}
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
		cfg.transport = NewEngine(RedirectPolicy{})
	}

	if cfg.clock == nil {
		cfg.clock = clock.System()
	}

	return &clientCredentials{
		endpoint: u.String(),
		redacted: redirectLocation(u),
		id:       clientID,
		secret:   clientSecret,
		cfg:      cfg,
	}, nil
}

// clientCredentials is the TokenSource ClientCredentials returns.
type clientCredentials struct {
	endpoint string
	redacted string
	id       string
	secret   string
	cfg      clientCredentialsConfig
}

// tokenResponse is the part of a token endpoint's successful answer the source reads. ExpiresIn is
// a json.Number so that a numeric string is accepted as well as a number.
type tokenResponse struct {
	AccessToken string      `json:"access_token"`
	TokenType   string      `json:"token_type"`
	ExpiresIn   json.Number `json:"expires_in"`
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

	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	if c.cfg.style == AuthBasic {
		credentials := url.QueryEscape(c.id) + ":" + url.QueryEscape(c.secret)
		req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(credentials)))
	}

	resp, err := c.cfg.transport.RoundTrip(req)
	if err != nil {
		if resp != nil {
			closeQuietly(resp.Body)
		}

		return Token{}, c.failed(0, transportCause(err))
	}

	now := c.cfg.clock.Now()

	defer closeQuietly(resp.Body)

	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxTokenResponseBytes+1))
	tooLarge := len(body) > maxTokenResponseBytes

	switch {
	case resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnauthorized:
		code := ""
		if readErr == nil && !tooLarge {
			code = oauthErrorCode(body)
		}

		return Token{}, &TokenRefusedError{Endpoint: c.redacted, StatusCode: resp.StatusCode, Code: code}
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		return Token{}, c.failed(resp.StatusCode, errors.New("the token endpoint answered an unexpected status"))
	case readErr != nil:
		return Token{}, c.failed(resp.StatusCode, redactBodyError(readErr))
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

	if !strings.EqualFold(tr.TokenType, "bearer") {
		return Token{}, c.failed(status, errors.New("the response's token_type is not Bearer"))
	}

	t := Token{AccessToken: tr.AccessToken}

	if tr.ExpiresIn != "" {
		seconds, err := tr.ExpiresIn.Int64()
		if err != nil || seconds <= 0 || seconds > math.MaxInt64/int64(time.Second) {
			return Token{}, c.failed(status, errors.New("the response's expires_in is not a positive whole number of seconds"))
		}

		t.Expiry = now.Add(time.Duration(seconds) * time.Second)
	}

	return t, nil
}

// failed returns the *TokenEndpointError of status and cause.
func (c *clientCredentials) failed(status int, cause error) error {
	return &TokenEndpointError{Endpoint: c.redacted, StatusCode: status, Err: cause}
}

// transportCause returns the cause of a Transport's error, redacted as an Engine redacts it and
// without the *url.Error around it, whose URL the TokenEndpointError already names.
func transportCause(err error) error {
	err = redactURLError(err)

	var urlErr *url.Error
	if errors.As(err, &urlErr) && urlErr.Err != nil {
		return urlErr.Err
	}

	return err
}

// oauthErrorCode returns the error field of a JSON OAuth error body, or "" when there is none or
// it is not a short token of letters, digits, '_', '.' and '-', so a body cannot put arbitrary
// text into an error.
func oauthErrorCode(body []byte) string {
	var answer struct {
		Error string `json:"error"`
	}

	if json.Unmarshal(body, &answer) != nil || answer.Error == "" || len(answer.Error) > maxOAuthErrorCodeLength {
		return ""
	}

	for _, r := range answer.Error {
		ok := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '.' || r == '-'
		if !ok {
			return ""
		}
	}

	return answer.Error
}
