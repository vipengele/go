package securityctx

import (
	"context"
	"errors"
	"fmt"
	"unicode"
	"unicode/utf8"

	"go.vipengele.org/commons/execctx"
)

// ErrInvalidPrincipal is the error Validate wraps, and Establish and RunAs return, for a nil
// principal and for one that names no valid user or service.
var ErrInvalidPrincipal = errors.New("securityctx: invalid principal")

// maxUserIDLength is the longest user ID, in bytes, Validate accepts.
const maxUserIDLength = 256

// Kind is the kind of a Principal: KindUser or KindSystem. Validate refuses every other Kind.
type Kind string

const (
	// KindUser is the kind of a person or an account acting through the work.
	KindUser Kind = "user"
	// KindSystem is the kind of a service acting on its own behalf.
	KindSystem Kind = "system"
)

// Principal is the identity work runs as, and what answers for the claims of that identity. User
// and System return one with no claims; an application may implement its own.
//
// An implementation returns the same Kind and ID for as long as it is in use, and its methods may
// be called concurrently. An implementation may hold a type that == panics on, so code that did
// not create two principals compares their Kind and ID, never the principals.
type Principal interface {
	// Kind returns whether the principal is a user or a service.
	Kind() Kind
	// ID returns the user ID or the service name the principal names.
	ID() string
	// HasClaim reports whether the principal has claim, comparing its type and value exactly. An
	// error means the answer cannot be told, which is not a refusal.
	HasClaim(ctx context.Context, claim Claim) (bool, error)
}

// principal is the Principal User and System return. It is comparable.
type principal struct {
	kind Kind
	id   string
}

// User returns the principal of the user id, which has no claims. Validate checks id; User does
// not.
func User(id string) Principal {
	return principal{kind: KindUser, id: id}
}

// System returns the principal of the service named service, which acts on its own behalf and has
// no claims. Validate checks service; System does not.
func System(service string) Principal {
	return principal{kind: KindSystem, id: service}
}

func (p principal) Kind() Kind { return p.kind }

func (p principal) ID() string { return p.id }

func (principal) HasClaim(context.Context, Claim) (bool, error) { return false, nil }

// Validate returns nil when p names a user or a service work can run as, and an error wrapping
// ErrInvalidPrincipal otherwise, including for a nil p. A user ID is 1 to 256 bytes of valid
// UTF-8 holding no control character, since it is written into every log record; a service name is
// one execctx.ValidServiceName accepts.
func Validate(p Principal) error {
	if p == nil {
		return fmt.Errorf("%w: no principal", ErrInvalidPrincipal)
	}
	id := p.ID()
	switch p.Kind() {
	case KindUser:
		switch {
		case id == "":
			return fmt.Errorf("%w: user ID is empty", ErrInvalidPrincipal)
		case len(id) > maxUserIDLength:
			return fmt.Errorf("%w: user ID is longer than %d bytes", ErrInvalidPrincipal, maxUserIDLength)
		case !utf8.ValidString(id):
			return fmt.Errorf("%w: user ID is not valid UTF-8", ErrInvalidPrincipal)
		}
		for _, r := range id {
			if unicode.IsControl(r) {
				return fmt.Errorf("%w: user ID holds a control character", ErrInvalidPrincipal)
			}
		}
		return nil
	case KindSystem:
		if !execctx.ValidServiceName(id) {
			return fmt.Errorf("%w: service name %q is not a valid service name", ErrInvalidPrincipal, id)
		}
		return nil
	default:
		return fmt.Errorf("%w: principal kind is neither user nor system", ErrInvalidPrincipal)
	}
}
