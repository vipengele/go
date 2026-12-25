package httpserver

import (
	"reflect"
	"slices"
	"sync"
)

// Binding is what an authenticator factory, given to Builder.Authenticator, configures the
// server it is built for through. What it records applies to that one server: the Builder and
// every other server it builds are unaffected.
//
// A Binding is safe for concurrent use while the factory runs, so goroutines the factory starts
// may register through it. Build seals it under its lock right after the factory returns, and a
// registration takes effect only if it is ordered before that return: the factory must wait for
// every goroutine that registers before it returns. A registration that races the return may or
// may not apply, and every later one, through a Binding the factory retains or hands on, is
// dropped and affects no server. A method given a value it rejects records the error, and Build
// returns the first one.
type Binding struct {
	mu        sync.Mutex
	done      bool
	err       error
	openPaths []string
	handlers  []ErrorHandler
}

// ErrorHandler adds h to the error handler chain, as Builder.ErrorHandler does. On an order tie,
// h is tried after every handler the Builder registered and every one a ServerConfigurer returned.
// A nil h is an error.
func (b *Binding) ErrorHandler(h ErrorHandler) {
	if h == nil {
		b.fail(errNilErrorHandler)
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.done || b.err != nil {
		return
	}
	b.handlers = append(b.handlers, h)
}

// UnauthenticatedPaths adds paths the authenticator skips, as Builder.UnauthenticatedPaths does.
// They add up with the Builder's own and with those of earlier calls. Like the Builder's, they are
// ignored on a server whose handler decides itself, by the Unauthenticated predicate of the
// HandlerConfig a ServerConfigurer returns, and Build logs a Warn naming them.
func (b *Binding) UnauthenticatedPaths(paths ...string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.done || b.err != nil {
		return
	}
	b.openPaths = append(b.openPaths, paths...)
}

// fail records err as the Binding's error unless one is recorded already or the Binding is dead.
func (b *Binding) fail(err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.done || b.err != nil {
		return
	}
	b.err = err
}

// close marks the Binding dead and returns a copy of the paths, the error handlers and the error
// it recorded. All are taken under the lock that marks it dead, so a registration either lands in
// the copy or finds the Binding dead and is dropped.
func (b *Binding) close() ([]string, []ErrorHandler, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.done = true
	return slices.Clone(b.openPaths), slices.Clone(b.handlers), b.err
}

// bind calls factory with a fresh Binding and returns the authenticator it returns and the paths
// and error handlers the Binding recorded. The Binding is dead once bind returns, whether factory
// returns or panics. The error is the first one the Binding recorded, or ErrNilAuthenticator when factory
// returns nil or an authenticator whose dynamic value is a nil pointer, map, slice, func, chan or
// interface.
func bind(factory func(*Binding) Authenticator) (Authenticator, []string, []ErrorHandler, error) {
	b := &Binding{}
	var (
		openPaths []string
		handlers  []ErrorHandler
		err       error
	)
	a := func() Authenticator {
		defer func() { openPaths, handlers, err = b.close() }()
		return factory(b)
	}()
	if err != nil {
		return nil, nil, nil, err
	}
	if isNilAuthenticator(a) {
		return nil, nil, nil, ErrNilAuthenticator
	}
	return a, openPaths, handlers, nil
}

// isNilAuthenticator reports whether a is nil or holds a nil value of a nilable kind, such as a
// typed nil pointer, which would panic on the first request that calls it.
func isNilAuthenticator(a Authenticator) bool {
	if a == nil {
		return true
	}
	switch v := reflect.ValueOf(a); v.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan, reflect.Interface:
		return v.IsNil()
	default:
		return false
	}
}
