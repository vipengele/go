package execctx

import (
	"context"
	"log/slog"
	"reflect"
	"strconv"
	"strings"
)

// Key names a Context property of type T. A key is identified by its name and T, so two keys made
// by NewKey with the same name and type read and write the same value, and keys with the same
// name and different types are separate properties.
type Key[T any] struct {
	k propKey
}

// NewKey returns the key of the property name of type T. The name is the attribute name under
// which Attrs writes the property, so it names no secret and no personal data. NewKey panics when
// name is empty, is the name of the group Attrs writes the ID and chain in, starts with that name
// and a dot, is security_context (the group securityctx writes the principal in) or starts with
// that name and a dot, is correlation_id, or is one of the record fields
// slog.TimeKey, slog.LevelKey, slog.MessageKey and slog.SourceKey, each compared without regard to case, since encoding/json matches struct
// fields case-insensitively. Attrs writes each property as a top-level attribute, so such a name
// would make a JSON record carry the field twice, or render in a text record exactly as the
// group's own field.
//
// Keys with the same name and different types are separate properties but are written under the
// same attribute name, so a name should not be reused across types when records are decoded as
// JSON.
func NewKey[T any](name string) Key[T] {
	first, _, _ := strings.Cut(name, ".")
	if name == "" || strings.EqualFold(first, groupKey) || strings.EqualFold(first, securityContextKey) ||
		strings.EqualFold(name, correlationIDKey) || isRecordField(name) {
		panic("execctx: invalid key name " + strconv.Quote(name))
	}
	return Key[T]{k: propKey{name: name, typ: reflect.TypeFor[T]()}}
}

// securityContextKey is the group commons/securityctx writes the principal in. execctx cannot
// import securityctx, so the name is repeated here.
const securityContextKey = "security_context"

func isRecordField(name string) bool {
	for _, f := range []string{slog.TimeKey, slog.LevelKey, slog.MessageKey, slog.SourceKey} {
		if strings.EqualFold(name, f) {
			return true
		}
	}
	return false
}

// Set writes v as the property's value on the node ctx holds, replacing a value Set wrote there
// before. It does nothing when ctx holds no node, the node is closed, or k was not made by NewKey.
//
// The value is shared with every Get and with every record Attrs writes, from any goroutine, so a
// value of a mutable type (a map, a slice, a pointer) must not be changed after Set unless it
// synchronises itself.
func (k Key[T]) Set(ctx context.Context, v T) {
	if k.k.typ == nil {
		return
	}
	if n := nodeFrom(ctx); n != nil {
		n.store(k.k, v)
	}
}

// Get returns the property's value on the nearest node, from the one ctx holds up to its root,
// that holds it, and false when none does, ctx holds no node or k was not made by NewKey. The lookup reads each node as it
// is at the call: a value an ancestor sets after ctx's node started is seen, and a value a
// descendant sets never is. Get reads one node at a time, from the nearest upward, so while Sets
// run concurrently on the chain it returns a value some node held when that node was read, not an
// atomic snapshot of the chain; work that needs a consistent value sets it before it starts the
// readers.
func (k Key[T]) Get(ctx context.Context) (T, bool) {
	var zero T
	if k.k.typ == nil {
		return zero, false
	}
	n := nodeFrom(ctx)
	if n == nil {
		return zero, false
	}
	v, ok := n.lookup(k.k)
	if !ok {
		return zero, false
	}
	// A nil set through an interface T is stored as a nil any, which no assertion to T accepts.
	// Any other value is a T, since T is part of the propKey it was stored under.
	if v == nil {
		return zero, true
	}
	return v.(T), true
}
