package httpserver

// Binding is what an authenticator factory, given to Builder.Authenticator, configures the
// server it is built for through. What it records applies to that one server: the Builder and
// every other server it builds are unaffected.
//
// A Binding is live only while the factory runs. Once the factory returns, every method is a
// no-op, so a Binding the factory retains cannot change the server afterwards. A method given a
// value it rejects records the error, and Build returns the first one.
type Binding struct {
	done      bool
	err       error
	openPaths []string
}

// UnauthenticatedPaths adds paths the authenticator skips, as Builder.UnauthenticatedPaths does.
// They add up with the Builder's own and with those of earlier calls.
func (b *Binding) UnauthenticatedPaths(paths ...string) {
	if b.done || b.err != nil {
		return
	}
	b.openPaths = append(b.openPaths, paths...)
}

// fail records err as the Binding's error unless one is recorded already or the Binding is dead.
func (b *Binding) fail(err error) {
	if b.done || b.err != nil {
		return
	}
	b.err = err
}

// bind calls factory with a fresh Binding and returns the authenticator it returns and the
// Binding, dead whether factory returns or panics. The error is the first one the Binding
// recorded, or ErrNilAuthenticator when factory returns nil.
func bind(factory func(*Binding) Authenticator) (Authenticator, *Binding, error) {
	b := &Binding{}
	a := func() Authenticator {
		defer func() { b.done = true }()
		return factory(b)
	}()
	if b.err != nil {
		return nil, nil, b.err
	}
	if a == nil {
		return nil, nil, ErrNilAuthenticator
	}
	return a, b, nil
}
