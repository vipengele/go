package securityctx

// Claim is something a Principal may be asked whether it has: a type and a value, both compared
// exactly.
type Claim interface {
	Type() string
	Value() string
}

// scopeType is the Type of a claim ScopeClaim returns, the claim name RFC 8693 gives a scope.
const scopeType = "scope"

type claim struct {
	typ   string
	value string
}

// ScopeClaim returns the claim of the scope name: its Type is "scope" and its Value is name.
func ScopeClaim(name string) Claim {
	return claim{typ: scopeType, value: name}
}

func (c claim) Type() string { return c.typ }

func (c claim) Value() string { return c.value }
