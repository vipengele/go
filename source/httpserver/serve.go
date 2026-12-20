package httpserver

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"runtime/debug"
	"sync"
	"time"

	"go.vipengele.org/commons/securityctx"
)

// StartOption configures Start and StartListener. The package defines none; a nil option is
// ignored.
type StartOption interface {
	applyStart()
}

// Serve binds srv.Addr, serves srv until ctx ends and then drains it within grace, as
// ServeListener describes.
func Serve(ctx context.Context, srv *http.Server, grace time.Duration) error {
	r, err := Start(ctx, srv)
	if err != nil {
		return err
	}
	return serveUntil(ctx, r, grace)
}

// ServeListener serves srv on l, a listener the caller bound, until ctx ends, and then drains it:
// Stop is called with a context that ends grace after ctx did, carrying ctx's values. A grace of
// zero or less closes every connection at once. When Serve returns before ctx ends, the connections
// it accepted are drained the same way, with a grace from that moment. The drain and the close cover
// every connection the server accepted but the hijacked ones, as Running.Stop describes.
//
// It does not call CheckListener, so a caller serving plain HTTP on a listener it bound calls
// CheckListener(ctx, srv, l, logger) first.
//
// It returns the start error of StartListener when the server never served. Otherwise it returns
// nil when the drain ended within the grace, an error matching ErrDrainTimeout when the grace ended
// first and the server was closed, and the error Serve returned, a *PanicError included, when the
// server stopped before ctx ended, joined to any error of its drain. Any other error of the drain is
// returned without ErrDrainTimeout. An error Serve returns during the drain, other than the
// http.ErrServerClosed of the drain itself, is joined to the result. It returns once Serve has
// returned and the drain has ended, unless the grace ends first.
//
// When the grace ends first it returns at once with an error matching ErrDrainTimeout, once the
// listener and every connection the server accepted but the hijacked ones are closed, without
// waiting for Serve: a handler hook such as ConnContext that blocks the accept loop keeps Serve
// running in the background until the hook returns, and an error Serve returns after that moment is
// not reported. A listener whose Close does not unblock a blocked Accept, which net.Listener
// requires, holds Serve the same way, and ServeListener then returns a short settle time after the
// grace ends, as Running.Stop describes.
func ServeListener(ctx context.Context, srv *http.Server, l net.Listener, grace time.Duration) error {
	r, err := StartListener(ctx, srv, l)
	if err != nil {
		return err
	}
	return serveUntil(ctx, r, grace)
}

// serveUntil waits for ctx to end or r to exit, stops r within grace and returns its outcome.
func serveUntil(ctx context.Context, r *Running, grace time.Duration) error {
	select {
	case <-r.Done():
		// Connections Serve accepted outlive its return, and the base context ends only with Stop.
		return errors.Join(r.Err(), stopWithin(ctx, r, grace))
	case <-ctx.Done():
	}
	drainErr := stopWithin(ctx, r, grace)
	if !errors.Is(drainErr, ErrDrainTimeout) {
		<-r.Done()
	}
	// Serve may be held by a hook blocking its accept loop; the grace bounds the wait for it, and Err
	// reports nil while Done is open.
	return errors.Join(drainErr, r.Err())
}

// stopWithin stops r with a context that ends grace from now and carries ctx's values. Its error
// matches ErrDrainTimeout only when the grace ran out.
func stopWithin(ctx context.Context, r *Running, grace time.Duration) error {
	stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), grace)
	defer cancel()
	err := r.Stop(stopCtx)
	if err != nil && stopCtx.Err() != nil {
		return fmt.Errorf("%w: %w", ErrDrainTimeout, err)
	}
	return err
}

// Start binds srv.Addr, ":http" when it is empty, and serves srv on the listener in a goroutine,
// returning once the address is bound. A failure to bind is returned, and nothing is served.
//
// See StartListener for how the server is served and stopped.
func Start(ctx context.Context, srv *http.Server, _ ...StartOption) (*Running, error) {
	if err := checkServer(srv); err != nil {
		return nil, err
	}
	var lc net.ListenConfig
	l, err := lc.Listen(ctx, "tcp", listenAddress(srv.Addr))
	if err != nil {
		return nil, fmt.Errorf("httpserver: %w", err)
	}
	return serve(ctx, srv, l), nil
}

// StartListener serves srv on l, a listener the caller has already bound, in a goroutine, and
// returns at once.
//
// It sets srv.BaseContext, replacing any function already there, to return a context that carries
// the values of ctx but not its cancellation, its deadline or its security context. Every request
// context derives from it, so handlers keep running when ctx ends, and a request runs as no
// principal until its authenticator establishes one: a principal established in ctx, such as a
// daemon's system principal, reaches no request. That context is cancelled only once the drain of
// Stop ends.
// It also sets srv.ConnState to a function that calls the one already there, if any, and tracks
// the connections the server accepted until they close or are hijacked, so that a Stop whose
// context ends first can close them.
//
// A server with a non-nil TLSConfig is served over TLS with srv.ServeTLS, and one with a nil
// TLSConfig over plain HTTP with srv.Serve; both are called Serve below. The TLSConfig carries the
// certificate: StartListener returns ErrNoCertificate when it sets none of Certificates,
// GetCertificate and GetConfigForClient.
//
// Serve takes l over and closes it when the server stops; a listener that is never served, because
// StartListener returned an error, stays the caller's to close. A nil srv is ErrNilServer and a nil
// l ErrNilListener. StartListener subscribes to no signal: the caller ends the server through
// Running.Stop, or through the context of Serve and ServeListener.
//
// StartListener does not call CheckListener, so a caller serving plain HTTP on a listener it bound
// calls CheckListener(ctx, srv, l, logger) first.
//
// srv belongs to the returned Running until Done closes. It must not be passed to another Start or
// StartListener, or served any other way, meanwhile: Start rewrites srv.BaseContext, and Stop shuts
// down the whole server.
func StartListener(ctx context.Context, srv *http.Server, l net.Listener, _ ...StartOption) (*Running, error) {
	if err := checkServer(srv); err != nil {
		return nil, err
	}
	if l == nil {
		return nil, ErrNilListener
	}
	return serve(ctx, srv, l), nil
}

// checkServer returns ErrNilServer for a nil srv and ErrNoCertificate for a TLSConfig with no
// certificate.
func checkServer(srv *http.Server) error {
	if srv == nil {
		return ErrNilServer
	}
	if srv.TLSConfig != nil && !hasCertificate(srv.TLSConfig) {
		return ErrNoCertificate
	}
	return nil
}

// hasCertificate reports whether c gives a TLS server a certificate to present.
func hasCertificate(c *tls.Config) bool {
	return len(c.Certificates) > 0 || c.GetCertificate != nil || c.GetConfigForClient != nil
}

// listenAddress returns the address Start binds for srv.Addr addr: ":http" when addr is empty.
func listenAddress(addr string) string {
	if addr == "" {
		return ":http"
	}
	return addr
}

// serve sets srv's base context from ctx, without its cancellation or security context, and
// launches Serve on l.
func serve(ctx context.Context, srv *http.Server, l net.Listener) *Running {
	base, cancel := context.WithCancel(securityctx.Detach(context.WithoutCancel(ctx)))
	srv.BaseContext = func(net.Listener) context.Context { return base }
	l = &onceCloseListener{Listener: l}
	r := &Running{
		srv:        srv,
		addr:       l.Addr(),
		l:          l,
		conns:      make(map[net.Conn]struct{}),
		cancelBase: cancel,
		served:     make(chan struct{}),
		done:       make(chan struct{}),
		drained:    make(chan struct{}),
		held:       make(chan struct{}),
	}

	connState := srv.ConnState
	srv.ConnState = func(c net.Conn, s http.ConnState) {
		if connState != nil {
			connState(c, s)
		}
		if s == http.StateHijacked || s == http.StateClosed {
			r.untrack(c)
		}
	}
	tl := trackingListener{Listener: l, r: r}
	run := func() error { return srv.Serve(tl) }
	if srv.TLSConfig != nil {
		run = func() error { return srv.ServeTLS(tl, "", "") }
	}
	go func() {
		err, panicked := guard(run)
		close(r.served)
		// ServeTLS can fail before it takes l over, leaving l open. l closes the caller's
		// listener once, so a Close after Serve's or Stop's does not reach it again.
		_ = l.Close()
		r.mu.Lock()
		stopping := r.stopping
		r.mu.Unlock()
		if stopping {
			<-r.drained
			// A Stop whose context ended closes l itself, so Accept can fail with net.ErrClosed
			// before the Close it starts marks the server closed.
			if !panicked && (errors.Is(err, http.ErrServerClosed) || errors.Is(err, net.ErrClosed)) {
				err = nil
			}
		}
		r.err = err
		close(r.done)
	}()
	return r
}

// guard calls f and recovers a panic into a *PanicError, reporting whether f panicked.
func guard(f func() error) (err error, panicked bool) {
	defer func() {
		if v := recover(); v != nil {
			err, panicked = &PanicError{Value: v, Stack: debug.Stack()}, true
		}
	}()
	return f(), false
}

// onceCloseListener closes the listener it wraps on its first Close and returns the error of that
// close from every Close. net/http, the goroutine serving the server and Stop each close it, and a
// caller's listener need not tolerate a second Close.
type onceCloseListener struct {
	net.Listener
	once sync.Once
	err  error
}

func (o *onceCloseListener) Close() error {
	o.once.Do(func() { o.err = o.Listener.Close() })
	return o.err
}

// trackingListener adds every connection it accepts to the tracked set of r, and records whether
// the accept loop of Serve is inside the caller's Accept or holds a connection it returned. Once
// shutdown has abandoned the accept loop, a connection the caller's Accept returns is closed
// unserved and Accept reports net.ErrClosed, so net/http serves nothing after Stop returned.
type trackingListener struct {
	net.Listener
	r *Running
}

func (t trackingListener) Accept() (net.Conn, error) {
	t.r.mu.Lock()
	t.r.holding = false
	t.r.inAccept = true
	t.r.mu.Unlock()
	c, err := t.Listener.Accept()
	t.r.mu.Lock()
	t.r.inAccept = false
	if err != nil {
		t.r.mu.Unlock()
		return c, err
	}
	if t.r.abandoned {
		t.r.mu.Unlock()
		_ = c.Close()
		return nil, net.ErrClosed
	}
	t.r.conns[c] = struct{}{}
	t.r.holding = true
	if t.r.expired {
		t.r.closeHeld()
	}
	t.r.mu.Unlock()
	return c, nil
}

// untrack drops c from the tracked set. The tracked connection is the one the listener accepted:
// c itself, or, when ServeTLS wrapped it, the connection under the *tls.Conn ConnState hands over.
func (r *Running) untrack(c net.Conn) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.conns, c)
	if tc, ok := c.(*tls.Conn); ok {
		delete(r.conns, tc.NetConn())
	}
}

// closeHeld closes held unless it is closed already. r.mu is held.
func (r *Running) closeHeld() {
	select {
	case <-r.held:
	default:
		close(r.held)
	}
}

// Running is a server Start or StartListener is serving.
type Running struct {
	srv  *http.Server
	addr net.Addr
	// l is the listener Serve takes over, closing the caller's listener once.
	l net.Listener

	// cancelBase cancels the context srv.BaseContext returns.
	cancelBase context.CancelFunc

	// served closes once Serve has returned, and with it the accept loop.
	served chan struct{}

	// done closes once Serve has returned and, when Stop has begun, the drain has ended; err is
	// written before it closes and read only after.
	done chan struct{}
	err  error

	// drained closes once Stop's drain has ended, after the base context is cancelled.
	drained chan struct{}

	// held closes, under mu, once expired and holding are both set: the accept loop is running
	// caller code, such as ConnContext, that Shutdown and Close wait for past their context.
	held chan struct{}

	mu sync.Mutex
	// stopping is set by the first Stop, before it shuts the server down.
	stopping bool
	// expired is set once shutdown has seen its context done.
	expired bool
	// holding is set while the accept loop holds a connection Accept returned, from that return
	// until it calls Accept again.
	holding bool
	// inAccept is set while the accept loop is inside the Accept of the caller's listener.
	inAccept bool
	// abandoned is set once shutdown has given up waiting for the accept loop, before it closes
	// the tracked connections.
	abandoned bool
	// conns holds every connection the server accepted that has neither closed nor been hijacked.
	conns map[net.Conn]struct{}
}

// Addr returns the address of the listener the server is served on.
func (r *Running) Addr() net.Addr { return r.addr }

// Done is closed once Serve has returned and any drain Stop began has ended.
func (r *Running) Done() <-chan struct{} { return r.done }

// Err returns why the server exited once Done is closed, and nil before.
//
// After Stop has begun, Serve returning http.ErrServerClosed, or net.ErrClosed from the listener
// Stop closes, is a clean exit and Err reports nil.
// Any other return from Serve, http.ErrServerClosed included when something other than Stop shut
// the server down, is reported. A panic in Serve is recovered into a *PanicError, which Err
// reports. A Shutdown or Close by anything other than Stop is reported only when Serve returned
// before Stop began; one that races a Stop cannot be told from its drain and reads as a clean exit.
func (r *Running) Err() error {
	select {
	case <-r.done:
		return r.err
	default:
		return nil
	}
}

// Stop calls srv.Shutdown with ctx: the server stops accepting, and requests in flight have until
// ctx is done to finish. When ctx is done first, Stop closes the listener and every connection the
// server accepted that no handler hijacked, and calls srv.Close. A connection a handler hijacks,
// such as a WebSocket or another upgrade, belongs to the handler: neither the drain nor the close
// covers it, so the handler watches its request context, cancelled once the drain ends, or closes
// the connection itself. Stop then cancels the base context, so handlers that watch their request
// context return, and waits for Serve to return.
//
// It returns ctx's error, joined to any error of Close, when the drain was cut short, and nil once
// Serve has returned after a drain that ended within ctx, which a server with no connection to
// drain does even when ctx is done before Stop begins. A second Stop waits for the first one's
// drain, returning ctx's error when ctx is done first.
//
// Stop returns once ctx is done even when net/http cannot finish closing, because a handler hook
// such as ConnContext is blocking the accept loop: it then returns ctx's error, with the base
// context cancelled, the listener closed and every connection the server accepted closed but the
// hijacked ones, the one inside the hook included, while Serve may still be running in the
// background and Done not yet closed. Serve returns, and Done closes, once that hook does.
//
// A caller's listener must unblock a blocked Accept when it is closed, as net.Listener requires.
// When it does not, Stop returns ctx's error, the same way, a short settle time after ctx is done,
// while Serve keeps running in the background until that Accept returns. A connection that Accept
// returns after Stop gave up is closed unserved. An accept loop running net/http's own code, such
// as its backoff of up to a second after a temporary Accept error, is waited for.
func (r *Running) Stop(ctx context.Context) error {
	r.mu.Lock()
	already := r.stopping
	r.stopping = true
	r.mu.Unlock()
	if already {
		return r.wait(ctx)
	}

	finished, err := r.shutdown(ctx)
	r.cancelBase()
	close(r.drained)
	if err != nil || !finished {
		return err
	}
	// Shutdown returned, so the accept loop has exited and Serve returns without waiting on a hook.
	<-r.done
	return nil
}

// listenerCloseSettle is how long shutdown waits, once ctx is done and the listener is closed, for
// Shutdown to return before it checks whether the accept loop is still inside the caller's Accept.
// An Accept that honours Close returns within microseconds of it, so a loop found there has an
// Accept the listener's Close does not unblock and is abandoned. A loop found anywhere else is
// running net/http's own code, such as its backoff after a temporary Accept error, and shutdown
// waits another listenerCloseSettle.
const listenerCloseSettle = 100 * time.Millisecond

// shutdown runs srv.Shutdown with ctx and, when it fails, srv.Close, reporting whether Shutdown
// returned. Both wait for the accept loop of Serve to exit, and a handler hook net/http runs inside
// that loop, such as ConnContext, can hold it indefinitely, as can the caller's listener when its
// Close does not unblock a blocked Accept.
//
// Once ctx is done, shutdown closes the listener, so an accept loop waiting in Accept exits, and
// waits for Shutdown, which returns as soon as the loop has exited. It stops waiting when the loop
// holds a connection Accept returned, where such a hook runs, or when the loop is still inside the
// caller's Accept listenerCloseSettle after the listener closed, because the caller's listener did
// not unblock Accept on Close as net.Listener requires. It then marks the loop abandoned, so a
// connection that Accept returns later is closed unserved, closes the listener and every tracked
// connection, starts Close and returns ctx's error, joined to Close's error when Close has returned
// already. The abandoned calls return once the accept loop exits.
func (r *Running) shutdown(ctx context.Context) (bool, error) {
	shut := make(chan error, 1)
	go func() { shut <- r.srv.Shutdown(ctx) }()
	select {
	case err := <-shut:
		return true, r.closeOnError(err)
	case <-ctx.Done():
	}
	r.mu.Lock()
	r.expired = true
	if r.holding {
		r.closeHeld()
	}
	r.mu.Unlock()
	_ = r.l.Close()
	settle := time.NewTimer(listenerCloseSettle)
	defer settle.Stop()
	for abandon := false; !abandon; {
		select {
		case err := <-shut:
			return true, r.closeOnError(err)
		case <-r.served:
			return true, r.closeOnError(<-shut)
		case <-r.held:
			abandon = true
		case <-settle.C:
			r.mu.Lock()
			abandon = r.inAccept
			r.mu.Unlock()
			if !abandon {
				settle.Reset(listenerCloseSettle)
			}
		}
	}
	closed := make(chan error, 1)
	go func() { closed <- r.srv.Close() }()
	r.mu.Lock()
	r.abandoned = true
	conns := make([]net.Conn, 0, len(r.conns))
	for c := range r.conns {
		conns = append(conns, c)
	}
	r.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
	select {
	case cerr := <-closed:
		return false, errors.Join(ctx.Err(), cerr)
	default:
		return false, ctx.Err()
	}
}

// closeOnError returns err joined to srv.Close's error when err is not nil. Shutdown has returned,
// so the accept loop has exited and Close does not wait on it.
func (r *Running) closeOnError(err error) error {
	if err != nil {
		return errors.Join(err, r.srv.Close())
	}
	return nil
}

// wait waits for Done to close, returning ctx's error when ctx is done first.
func (r *Running) wait(ctx context.Context) error {
	select {
	case <-r.done:
		return nil
	default:
	}
	select {
	case <-r.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
