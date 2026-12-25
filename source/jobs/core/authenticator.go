package core

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"go.vipengele.org/commons/securityctx"
)

// ErrUnauthenticated means a request carries no credential, or one that does not verify.
var ErrUnauthenticated = errors.New("unauthenticated")

// Authenticator signs the requests a caller sends and verifies the requests it receives. It
// authenticates only: what a Principal may do is not its concern.
type Authenticator interface {
	// Sign adds the caller's credential to r.
	Sign(ctx context.Context, r *http.Request) error
	// Verify returns the securityctx.Principal r authenticates as, or an error wrapping ErrUnauthenticated.
	Verify(ctx context.Context, r *http.Request) (securityctx.Principal, error)
}

// BearerAuthenticator authenticates with one static bearer token, shared by every caller, as the
// Principal it holds. A Principal securityctx.Validate refuses authenticates no request.
type BearerAuthenticator struct {
	token     string
	principal securityctx.Principal
}

// NewBearerAuthenticator returns a BearerAuthenticator for token that authenticates as principal.
// An empty token returns an error wrapping ErrInvalid, since it would verify a request that carries
// no credential, a token that starts with a space returns one too, since Verify ignores the spaces
// before the presented token and such a token could never verify, a token that ends in a space or
// tab or contains a control character returns one as well, since an HTTP header value cannot carry
// it intact, and a principal securityctx.Validate refuses, a nil one included, returns one too, since it
// could authenticate no request. The errors omit the token.
func NewBearerAuthenticator(token string, principal securityctx.Principal) (*BearerAuthenticator, error) {
	if token == "" {
		return nil, invalidf("bearer token is empty")
	}
	if strings.HasPrefix(token, " ") {
		return nil, invalidf("bearer token starts with a space")
	}
	if strings.HasSuffix(token, " ") || strings.HasSuffix(token, "\t") {
		return nil, invalidf("bearer token ends in a space or tab")
	}
	if strings.ContainsFunc(token, func(r rune) bool { return r < 0x20 && r != '\t' || r == 0x7f }) {
		return nil, invalidf("bearer token contains a control character")
	}
	if securityctx.Validate(principal) != nil {
		return nil, invalidf("principal is not valid")
	}
	return &BearerAuthenticator{token: token, principal: principal}, nil
}

// Sign sets the Authorization header to "Bearer <token>".
func (a *BearerAuthenticator) Sign(_ context.Context, r *http.Request) error {
	r.Header.Set("Authorization", "Bearer "+a.token)
	return nil
}

// Verify accepts a request whose Authorization header is "Bearer <token>", the scheme matched
// without regard to case and spaces before the token ignored, and returns the Principal a holds.
// When securityctx.Validate refuses that Principal it returns an error wrapping ErrUnauthenticated and
// securityctx.ErrInvalidPrincipal. That error differs from the one a wrong token returns and
// carries no configured value, since the Validate text can quote the service name.
func (a *BearerAuthenticator) Verify(_ context.Context, r *http.Request) (securityctx.Principal, error) {
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return nil, ErrUnauthenticated
	}
	token = strings.TrimLeft(token, " ")
	if token == "" {
		return nil, ErrUnauthenticated
	}
	// Comparing digests keeps the comparison constant-time in the length of the token as well.
	got, want := sha256.Sum256([]byte(token)), sha256.Sum256([]byte(a.token))
	if subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
		return nil, ErrUnauthenticated
	}
	if securityctx.Validate(a.principal) != nil {
		return nil, fmt.Errorf("%w: no valid principal is configured: %w", ErrUnauthenticated, securityctx.ErrInvalidPrincipal)
	}
	return a.principal, nil
}

// NoopAuthenticator signs nothing and verifies every request as the Principal it holds. It is for
// tests; a deployment that uses it accepts any caller. The zero NoopAuthenticator, and one holding a
// Principal securityctx.Validate refuses, authenticates no request.
type NoopAuthenticator struct {
	principal securityctx.Principal
}

// NewNoopAuthenticator returns a NoopAuthenticator that authenticates every request as principal.
func NewNoopAuthenticator(principal securityctx.Principal) NoopAuthenticator {
	return NoopAuthenticator{principal: principal}
}

// Sign leaves r as it is.
func (NoopAuthenticator) Sign(context.Context, *http.Request) error { return nil }

// Verify returns the Principal a holds. When securityctx.Validate refuses it, Verify returns an error wrapping
// ErrUnauthenticated and securityctx.ErrInvalidPrincipal that carries no configured value, since
// the Validate text can quote the service name.
func (a NoopAuthenticator) Verify(context.Context, *http.Request) (securityctx.Principal, error) {
	if securityctx.Validate(a.principal) != nil {
		return nil, fmt.Errorf("%w: no valid principal is configured: %w", ErrUnauthenticated, securityctx.ErrInvalidPrincipal)
	}
	return a.principal, nil
}
