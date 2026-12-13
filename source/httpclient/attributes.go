package httpclient

import (
	"context"
	"sync"
)

// Attributes holds the values the Filters of one request share. A Filter reads and writes them
// through the request's context, with a typed Key, so a Filter that sits further in the chain sees
// what an earlier one set. It is safe for concurrent use.
//
// An Attributes is made by WithAttributes and found by AttributesFrom; its zero value is also
// ready to use.
type Attributes struct {
	mu     sync.RWMutex
	values map[string]any
}

// A Key names one attribute and fixes the type of its value. Keys are compared by name, so two
// keys of the same name address the same attribute; Get reports a value of another type as
// absent.
type Key[T any] struct {
	name string
}

// NewKey returns the key of the attribute called name.
func NewKey[T any](name string) Key[T] {
	return Key[T]{name: name}
}

// Name returns the name the key was made with.
func (k Key[T]) Name() string {
	return k.name
}

// Set stores v under the key in a, replacing a value already there. It panics when a is nil;
// AttributesFrom returns nil for a context WithAttributes has not reached.
func (k Key[T]) Set(a *Attributes, v T) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.values == nil {
		a.values = make(map[string]any)
	}

	if any(v) == nil {
		a.values[k.name] = nilValue[T]{}

		return
	}

	a.values[k.name] = v
}

// nilValue is what Set stores for a nil v. It carries T, so a nil stored through a Key[error] is
// present for another Key[error] of that name and absent for a Key[fmt.Stringer].
type nilValue[T any] struct{}

// storedNil is implemented by every nilValue, whatever its T.
type storedNil interface {
	storedNil()
}

func (nilValue[T]) storedNil() {}

// Get returns the value stored under the key in a. It reports false, with T's zero value, when a
// is nil, when nothing is stored, or when the value stored under the name is not a T. A nil stored
// through a Key whose T is an interface type is a value: Get returns nil and true for a Key of that
// T, and nil and false for a Key of any other T, any included.
func (k Key[T]) Get(a *Attributes) (T, bool) {
	var zero T

	if a == nil {
		return zero, false
	}

	a.mu.RLock()
	defer a.mu.RUnlock()

	raw := a.values[k.name]
	if _, isNil := raw.(nilValue[T]); isNil {
		return zero, true
	}

	// A nil stored through a Key of another type is absent, and its marker never reaches the
	// caller, not even through a Key[any] whose type assertion would accept it.
	if _, isNil := raw.(storedNil); isNil {
		return zero, false
	}

	v, ok := raw.(T)
	if !ok {
		return zero, false
	}

	return v, true
}

type attributesKey struct{}

type attemptKey struct{}

// WithAttributes returns a context that carries an Attributes. A context that already carries one
// is returned as it is, so every layer that calls it shares the one set.
func WithAttributes(ctx context.Context) context.Context {
	if AttributesFrom(ctx) != nil {
		return ctx
	}

	return context.WithValue(ctx, attributesKey{}, &Attributes{})
}

// AttributesFrom returns the Attributes ctx carries, or nil when WithAttributes has not been
// applied to it or to a context it derives from.
func AttributesFrom(ctx context.Context) *Attributes {
	a, _ := ctx.Value(attributesKey{}).(*Attributes)

	return a
}

// WithAttempt returns a context that records n as the number of the attempt, counted from 1. A
// Filter that sends a request more than once sets the number on a context derived for each
// attempt and sends a clone of the request with that context, so the attempts in flight do not
// overwrite one another and the request it was given stays unchanged.
func WithAttempt(ctx context.Context, n int) context.Context {
	return context.WithValue(ctx, attemptKey{}, n)
}

// Attempt returns the number of the attempt ctx records, counted from 1. It is 1 for a context no
// WithAttempt has reached, and for one that recorded a number below 1.
func Attempt(ctx context.Context) int {
	n, _ := ctx.Value(attemptKey{}).(int)
	if n < 1 {
		return 1
	}

	return n
}
