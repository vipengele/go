package securityctx

import (
	"errors"
	"fmt"
	"unicode"
	"unicode/utf8"

	"go.vipengele.org/commons/execctx"
)

// ErrInvalidPrincipal is the error Validate wraps, and Establish and RunAs return, for a principal
// that names no valid user or service.
var ErrInvalidPrincipal = errors.New("securityctx: invalid principal")

// maxUserIDLength is the longest user ID, in bytes, Validate accepts.
const maxUserIDLength = 256

// Kind is the kind of a Principal: KindUser or KindSystem. The zero Kind is that of the zero
// Principal, which names no one.
type Kind string

const (
	// KindUser is the kind of a principal User returns: a person or an account acting through the
	// work.
	KindUser Kind = "user"
	// KindSystem is the kind of a principal System returns: a service acting on its own behalf.
	KindSystem Kind = "system"
)

// Principal is the identity work runs as. User and System return one; the zero Principal names no
// one and fails Validate. A Principal is a comparable value.
type Principal struct {
	kind Kind
	id   string
}

// User returns the principal of the user id. Validate checks id; User does not.
func User(id string) Principal {
	return Principal{kind: KindUser, id: id}
}

// System returns the principal of the service named service, which acts on its own behalf.
// Validate checks service; System does not.
func System(service string) Principal {
	return Principal{kind: KindSystem, id: service}
}

// Kind returns the kind of p, and "" for the zero Principal.
func (p Principal) Kind() Kind { return p.kind }

// ID returns the user ID or the service name p names.
func (p Principal) ID() string { return p.id }

// Validate returns nil when p names a user or a service it can run as, and an error wrapping
// ErrInvalidPrincipal otherwise. A user ID is 1 to 256 bytes of valid UTF-8 holding no control
// character, since it is written into every log record; a service name is one
// execctx.ValidServiceName accepts.
func (p Principal) Validate() error {
	switch p.kind {
	case KindUser:
		switch {
		case p.id == "":
			return fmt.Errorf("%w: user ID is empty", ErrInvalidPrincipal)
		case len(p.id) > maxUserIDLength:
			return fmt.Errorf("%w: user ID is longer than %d bytes", ErrInvalidPrincipal, maxUserIDLength)
		case !utf8.ValidString(p.id):
			return fmt.Errorf("%w: user ID is not valid UTF-8", ErrInvalidPrincipal)
		}
		for _, r := range p.id {
			if unicode.IsControl(r) {
				return fmt.Errorf("%w: user ID holds a control character", ErrInvalidPrincipal)
			}
		}
		return nil
	case KindSystem:
		if !execctx.ValidServiceName(p.id) {
			return fmt.Errorf("%w: service name %q is not a valid service name", ErrInvalidPrincipal, p.id)
		}
		return nil
	default:
		return fmt.Errorf("%w: no principal kind", ErrInvalidPrincipal)
	}
}
