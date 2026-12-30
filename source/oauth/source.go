package oauth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"go.vipengele.org/httpclient"
)

// callbackTimeout bounds the context a Source gives its callbacks.
const callbackTimeout = 10 * time.Second

// maxExpiry is the last second of the year 9999, after which a time.Time has no usual text form.
const maxExpiry = 253402300799

// A Source is an httpclient.TokenSource over a refresh token, which it replaces with each new one the
// provider issues. It is safe for concurrent use and calls the endpoint for one Token at a time, so it
// never redeems one refresh token twice at once. A provider that detects such a reuse may end the whole
// grant. Formatting it writes a placeholder.
type Source struct {
	client         *Client
	idToken        bool
	onRefreshToken func(ctx context.Context, refreshToken string)
	onRefused      func(ctx context.Context, err *httpclient.TokenRefusedError)

	// slot is held by the one call of Token that uses refreshToken.
	slot         chan struct{}
	refreshToken string

	stopOnce sync.Once
	stopped  chan struct{}
}

var _ httpclient.TokenSource = (*Source)(nil)

// A SourceOption adjusts a Source.
type SourceOption func(*Source) error

// WithIDToken makes Token hand out the ID token, with the expiry the ID token itself carries, for a
// server that takes ID tokens as bearer credentials. An answer without an ID token is then a
// *httpclient.TokenEndpointError.
func WithIDToken() SourceOption {
	return func(s *Source) error {
		s.idToken = true

		return nil
	}
}

// WithOnRefreshToken sets the function told of each new refresh token, so the program can store it. A
// provider that replaces refresh tokens has ended the old one by then. httpclient.OAuth2 renews beside
// a request, so nothing else tells the program.
//
// f runs before Token returns, one call at a time, and Stop waits for it. Its context does not end with
// that of Token, so a token that arrived at the last moment is still stored, and ends after 10 seconds.
// f returns promptly when it does, and calls neither Token nor Stop.
func WithOnRefreshToken(f func(ctx context.Context, refreshToken string)) SourceOption {
	return func(s *Source) error {
		if f == nil {
			return &ConfigError{Field: "OnRefreshToken", Reason: "is nil"}
		}

		s.onRefreshToken = f

		return nil
	}
}

// WithOnRefused sets the function told each time the provider refuses to renew. With the Code
// invalid_grant the refresh token has ended and the person has to sign in again. An endpoint that could
// not be reached is not a refusal. f is called under the rules of WithOnRefreshToken.
func WithOnRefused(f func(ctx context.Context, err *httpclient.TokenRefusedError)) SourceOption {
	return func(s *Source) error {
		if f == nil {
			return &ConfigError{Field: "OnRefused", Reason: "is nil"}
		}

		s.onRefused = f

		return nil
	}
}

// TokenSource returns a Source that starts from refreshToken, or a *ConfigError. A program calls its
// Stop before it exits.
func (c *Client) TokenSource(refreshToken string, opts ...SourceOption) (*Source, error) {
	if refreshToken == "" {
		return nil, &ConfigError{Field: "RefreshToken", Reason: "is empty"}
	}

	s := &Source{
		client:         c,
		onRefreshToken: func(context.Context, string) {},
		onRefused:      func(context.Context, *httpclient.TokenRefusedError) {},
		slot:           make(chan struct{}, 1),
		refreshToken:   refreshToken,
		stopped:        make(chan struct{}),
	}

	for _, opt := range opts {
		if err := opt(s); err != nil {
			return nil, err
		}
	}

	return s, nil
}

// Format writes a placeholder, because a Source holds the refresh token.
func (*Source) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte(redacted)) }

// Token renews and returns the access token, or the ID token under WithIDToken. A refusal is a
// *httpclient.TokenRefusedError. Any other failure is a *httpclient.TokenEndpointError, whose cause is
// ErrStopped after Stop.
//
// When ctx ends while the provider is answering, a new refresh token in that answer is lost.
func (s *Source) Token(ctx context.Context) (httpclient.Token, error) {
	select {
	case s.slot <- struct{}{}:
		defer func() { <-s.slot }()
	case <-s.stopped:
		return httpclient.Token{}, s.client.endpointError(0, ErrStopped)
	case <-ctx.Done():
		return httpclient.Token{}, s.client.endpointError(0, ctx.Err())
	}

	// Stop may have come first even though the slot was free. Once it holds the slot itself, every
	// later call ends here.
	select {
	case <-s.stopped:
		return httpclient.Token{}, s.client.endpointError(0, ErrStopped)
	default:
	}

	t, err := s.client.Refresh(ctx, s.refreshToken)

	callbackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), callbackTimeout)
	defer cancel()

	// An answer that is unusable otherwise can still replace the refresh token.
	if t.RefreshToken != s.refreshToken {
		s.refreshToken = t.RefreshToken
		s.onRefreshToken(callbackCtx, t.RefreshToken)
	}

	if err != nil {
		var refused *httpclient.TokenRefusedError
		if errors.As(err, &refused) {
			s.onRefused(callbackCtx, refused)
		}

		return httpclient.Token{}, err
	}

	if !s.idToken {
		return httpclient.Token{AccessToken: t.AccessToken, Expiry: t.Expiry}, nil
	}

	expiry, ok := idTokenExpiry(t.IDToken)
	if !ok {
		return httpclient.Token{}, s.client.endpointError(http.StatusOK, errors.New("the response carries no id_token with an expiry"))
	}

	return httpclient.Token{AccessToken: t.IDToken, Expiry: expiry}, nil
}

// Stop makes every later Token fail without calling the endpoint, and waits for a call already running,
// its callbacks included, so the program does not exit before a new refresh token is stored. It returns
// ctx's error when ctx ends first; the Source is stopped all the same. It can be called again. Give it
// a context of its own, not that of a request, long enough for a renewal and its callbacks.
func (s *Source) Stop(ctx context.Context) error {
	s.stopOnce.Do(func() { close(s.stopped) })

	select {
	case s.slot <- struct{}{}:
		<-s.slot

		return nil
	case <-ctx.Done():
		return fmt.Errorf("oauth: waiting for a token request to end: %w", ctx.Err())
	}
}

// idTokenExpiry reads the exp claim of an ID token without verifying the token.
func idTokenExpiry(idToken string) (time.Time, bool) {
	parts := strings.Split(idToken, ".")
	if len(parts) != 3 {
		return time.Time{}, false
	}

	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return time.Time{}, false
	}

	var claims struct {
		Expiry float64 `json:"exp"`
	}

	if json.Unmarshal(payload, &claims) != nil || claims.Expiry <= 0 || claims.Expiry > maxExpiry {
		return time.Time{}, false
	}

	return time.Unix(int64(claims.Expiry), 0), true
}
