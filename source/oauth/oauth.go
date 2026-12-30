package oauth

import (
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"go.vipengele.org/commons/clock"
	"go.vipengele.org/httpclient"
)

const redacted = "[REDACTED:credential]"

// Config describes the provider and the app registered with it. Each URL is an https URL, or an http
// one whose host is localhost or a loopback IP address.
type Config struct {
	// AuthorizationURL is the page the browser opens.
	AuthorizationURL string

	// TokenURL is the endpoint that issues tokens.
	TokenURL string

	// RevocationURL is the endpoint that revokes them (RFC 7009). Without it Revoke fails.
	RevocationURL string

	// ClientID identifies the app.
	ClientID string

	// Scopes are what the app asks for. A provider issues an ID token for the scope openid.
	Scopes []string

	// AuthParams are further parameters of the authorization request. A parameter the package sets
	// itself is refused. The values, and any query of AuthorizationURL, are part of the URL SignIn gives
	// its open, which other accounts can see when open passes it to a command. Neither may hold anything
	// private, such as an email address in login_hint or a token in id_token_hint.
	AuthParams map[string]string
}

// A Client signs people in with one provider. It is safe for concurrent use. Formatting it, alone or in
// an exported field, writes a placeholder. The client secret is written where the standard library does
// not call the methods of a value: a Client value in an unexported field of a struct that is formatted or
// logged, and one formatted with %p.
type Client struct {
	cfg       Config
	secret    string
	transport httpclient.Transport
	clock     clock.Clock
	// callbackConnTimeout bounds how long the callback server waits on a connection.
	callbackConnTimeout time.Duration
}

// An Option adjusts a Client.
type Option func(*Client) error

// WithClientSecret sets the client secret, for a provider that gives one to native apps. It is sent in
// the form of each token and revocation request. A secret shipped in an app is not confidential, which
// is why PKCE is always on.
func WithClientSecret(secret string) Option {
	return func(c *Client) error {
		c.secret = secret

		return nil
	}
}

// WithTransport sets the Transport of the token and revocation requests. The default follows no
// redirect. The body of these requests and of their responses holds secrets, so t must not log bodies,
// as an httpclient.Client can be told to, and must not follow a redirect to another host.
func WithTransport(t httpclient.Transport) Option {
	return func(c *Client) error {
		if t == nil {
			return &ConfigError{Field: "Transport", Reason: "is nil"}
		}

		c.transport = t

		return nil
	}
}

// WithClock sets the clock an access token's expiry is computed on. The default is clock.System().
func WithClock(cl clock.Clock) Option {
	return func(c *Client) error {
		if cl == nil {
			return &ConfigError{Field: "Clock", Reason: "is nil"}
		}

		c.clock = cl

		return nil
	}
}

// New returns a Client, or a *ConfigError.
func New(cfg Config, opts ...Option) (*Client, error) {
	cfg.Scopes = slices.Clone(cfg.Scopes)
	cfg.AuthParams = maps.Clone(cfg.AuthParams)

	if err := cfg.check(); err != nil {
		return nil, err
	}

	c := &Client{
		cfg: cfg,
		// A Transport of its own, since any package can replace http.DefaultTransport with one that logs.
		transport: httpclient.NewClientEngine(&http.Client{
			Transport: defaultTransport(),
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}),
		clock:               clock.System(),
		callbackConnTimeout: callbackConnTimeout,
	}

	for _, opt := range opts {
		if err := opt(c); err != nil {
			return nil, err
		}
	}

	return c, nil
}

// defaultTransport bounds the connect and the TLS handshake. ForceAttemptHTTP2 keeps HTTP/2, which
// net/http leaves off under a DialContext of the caller's own.
func defaultTransport() *http.Transport {
	return &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		DialContext:         defaultDialer().DialContext,
		ForceAttemptHTTP2:   true,
		TLSHandshakeTimeout: 10 * time.Second,
	}
}

func defaultDialer() *net.Dialer { return &net.Dialer{Timeout: 30 * time.Second} }

// Format writes a placeholder, because a Client holds the client secret.
func (Client) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte(redacted)) }

func (cfg *Config) check() error {
	if err := checkEndpoint("AuthorizationURL", cfg.AuthorizationURL); err != nil {
		return err
	}

	if err := checkEndpoint("TokenURL", cfg.TokenURL); err != nil {
		return err
	}

	if cfg.RevocationURL != "" {
		if err := checkEndpoint("RevocationURL", cfg.RevocationURL); err != nil {
			return err
		}
	}

	if cfg.ClientID == "" {
		return &ConfigError{Field: "ClientID", Reason: "is empty"}
	}

	for _, s := range cfg.Scopes {
		if s == "" || strings.ContainsAny(s, " \t\r\n") {
			return &ConfigError{Field: "Scopes", Reason: "a scope is empty or holds a space"}
		}
	}

	for name := range cfg.AuthParams {
		switch name {
		case "response_type", "client_id", "redirect_uri", "scope", "state", "code_challenge", "code_challenge_method":
			return &ConfigError{Field: "AuthParams", Reason: "the package sets " + name + " itself"}
		}
	}

	return nil
}

// checkEndpoint refuses a URL that would carry the sign-in or its tokens unencrypted.
func checkEndpoint(field, raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return &ConfigError{Field: field, Reason: "is not an absolute http or https URL without userinfo"}
	}

	if u.Scheme == "http" && u.Hostname() != "localhost" && !net.ParseIP(u.Hostname()).IsLoopback() {
		return &ConfigError{Field: field, Reason: "http is only for localhost or a loopback IP address"}
	}

	return nil
}

// Tokens are what the provider issued.
//
// Formatting or marshalling Tokens, alone or in an exported field, writes a placeholder in their place,
// so a program that stores a token reads its field and does not persist the struct as JSON or with encoding/gob. The tokens
// are written where the standard library does not call the methods of a value: Tokens in an unexported
// field of a struct that is formatted or logged, and ones formatted with %p.
type Tokens struct {
	// AccessToken is the bearer credential for the provider's APIs.
	AccessToken string

	// RefreshToken obtains new tokens. It is empty when the provider issued none.
	RefreshToken string

	// IDToken says who signed in, to a server that verifies it. The package does not verify it. It is
	// empty when the provider issued none.
	IDToken string

	// Expiry is when the access token stops being valid; the zero time means the provider did not say.
	Expiry time.Time
}

// Format writes a placeholder.
func (Tokens) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte(redacted)) }

// LogValue returns a placeholder.
func (Tokens) LogValue() slog.Value { return slog.StringValue(redacted) }

// MarshalText returns a placeholder, which JSON writes, as do the handlers of log/slog for Tokens in a
// field.
func (Tokens) MarshalText() ([]byte, error) { return []byte(redacted), nil }

// MarshalBinary returns a placeholder, which encoding/gob writes.
func (Tokens) MarshalBinary() ([]byte, error) { return []byte(redacted), nil }
