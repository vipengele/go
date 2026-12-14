package httpclient

import (
	"context"
	"sync"
	"time"
)

// A Token is an OAuth2 access token. A zero Expiry means the token carries no expiry, so it is
// replaced only after a 401.
type Token struct {
	// AccessToken is the bearer credential.
	AccessToken string

	// Expiry is when the token stops being valid; the zero time means it never does.
	Expiry time.Time
}

// A TokenSource obtains a Token from the token endpoint.
type TokenSource interface {
	// Token requests a fresh token. A refusal is a *TokenRefusedError and any other failure a
	// *TokenEndpointError.
	Token(ctx context.Context) (Token, error)
}

// A TokenStore keeps the current Token between requests. An implementation is safe for concurrent
// use.
type TokenStore interface {
	// Load returns the stored token, and false when none is stored.
	Load(ctx context.Context) (Token, bool, error)

	// Save replaces the stored token.
	Save(ctx context.Context, t Token) error
}

type memoryTokenStore struct {
	mu    sync.Mutex
	token Token
	set   bool
}

// NewMemoryTokenStore returns a TokenStore that holds the token in memory, empty until the first
// Save. It is safe for concurrent use.
func NewMemoryTokenStore() TokenStore {
	return &memoryTokenStore{}
}

func (s *memoryTokenStore) Load(context.Context) (Token, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.token, s.set, nil
}

func (s *memoryTokenStore) Save(_ context.Context, t Token) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.token, s.set = t, true

	return nil
}
