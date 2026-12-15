package core

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"net/http"
	"strings"
)

// ErrUnauthenticated means a request carries no credential, or one that does not verify.
var ErrUnauthenticated = errors.New("unauthenticated")

// BearerSubject is the Subject of the Principal a BearerAuthenticator verifies.
const BearerSubject = "bearer"

// Authenticator signs the requests a caller sends and verifies the requests it receives. It
// authenticates only: what a Principal may do is not its concern.
type Authenticator interface {
	// Sign adds the caller's credential to r.
	Sign(ctx context.Context, r *http.Request) error
	// Verify returns the Principal r authenticates as, or an error wrapping ErrUnauthenticated.
	Verify(ctx context.Context, r *http.Request) (Principal, error)
}

// BearerAuthenticator authenticates with one static bearer token, shared by every caller.
type BearerAuthenticator struct {
	token string
}

// NewBearerAuthenticator returns a BearerAuthenticator for token. An empty token returns an error
// wrapping ErrInvalid, since it would verify a request that carries no credential.
func NewBearerAuthenticator(token string) (*BearerAuthenticator, error) {
	if token == "" {
		return nil, invalidf("bearer token is empty")
	}
	return &BearerAuthenticator{token: token}, nil
}

// Sign sets the Authorization header to "Bearer <token>".
func (a *BearerAuthenticator) Sign(_ context.Context, r *http.Request) error {
	r.Header.Set("Authorization", "Bearer "+a.token)
	return nil
}

// Verify accepts a request whose Authorization header is "Bearer <token>", the scheme matched
// without regard to case, and returns the Principal with BearerSubject.
func (a *BearerAuthenticator) Verify(_ context.Context, r *http.Request) (Principal, error) {
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return Principal{}, ErrUnauthenticated
	}
	// Comparing digests keeps the comparison constant-time in the length of the token as well.
	got, want := sha256.Sum256([]byte(token)), sha256.Sum256([]byte(a.token))
	if subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
		return Principal{}, ErrUnauthenticated
	}
	return Principal{Subject: BearerSubject}, nil
}

// NoopAuthenticator signs nothing and verifies every request as the anonymous, zero Principal. It
// is for tests; a deployment that uses it accepts any caller.
type NoopAuthenticator struct{}

// Sign leaves r as it is.
func (NoopAuthenticator) Sign(context.Context, *http.Request) error { return nil }

// Verify returns the zero Principal.
func (NoopAuthenticator) Verify(context.Context, *http.Request) (Principal, error) {
	return Principal{}, nil
}
