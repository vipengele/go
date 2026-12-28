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

// A TokenSource obtains a Token from the token endpoint, for one credential identity. The auth
// Filter shares the token it returns among every request through the Filter, so the values of ctx
// serve cancellation and tracing only and must not select credentials; a caller with several
// identities uses one TokenSource, one Filter and one Client per identity. Token returns promptly
// once ctx is done: the auth Filter stops waiting for a call that outlives its refresh timeout
// several times over and calls the source again, once while that call runs: a second call that also
// never returns stops every later refresh. A source that rotates refresh tokens can then
// redeem, in that second call, a refresh token the hung call already used, and an authorization
// server that detects the reuse may revoke the whole token family. A call can also outlive every
// request, because a request whose token still works does not wait for it, and one can start after the
// last request returned. A program that exits during a call can lose the refresh token the endpoint
// has just issued, so a source that rotates refresh tokens gives its program a way to stop it before
// the program exits: from then on Token fails without calling the endpoint, and stopping waits for a
// call already running.
type TokenSource interface {
	// Token requests a fresh token. A refusal is a *TokenRefusedError and any other failure a
	// *TokenEndpointError.
	Token(ctx context.Context) (Token, error)
}

// A TokenStore keeps the current Token between requests. An implementation is safe for concurrent
// use. It holds the token of one credential identity: the auth Filter reads and replaces it for
// every request through the Filter, so the values of ctx serve cancellation and tracing only and
// must not select a token. Each method returns promptly once ctx is done. The auth Filter never
// stops waiting for a Save, only for a TokenSource call: a Save that never returns stops every later
// refresh.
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
