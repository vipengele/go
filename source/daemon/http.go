package daemon

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"

	"go.vipengele.org/httpserver"
)

// DefaultHTTPOrder is the Order of a Runner built by NewHTTPServer or NewHTTPServerListener
// without WithOrder. It is above the default Order of 0, so the server starts after the Runners
// it depends on and is stopped before them: it stops accepting requests while the work its
// handlers call is still running.
const DefaultHTTPOrder = 100

// defaultHTTPName is the Name of an HTTP Runner built without WithHTTPName.
const defaultHTTPName = "http"

// ErrNilServer is what Start returns on an HTTP Runner built with a nil *http.Server. It is
// httpserver.ErrNilServer.
var ErrNilServer = httpserver.ErrNilServer

// ErrNoCertificate is what Start returns on an HTTP Runner whose server has a TLSConfig with no
// Certificates, GetCertificate or GetConfigForClient: such a server has no certificate to present.
// It is httpserver.ErrNoCertificate.
var ErrNoCertificate = httpserver.ErrNoCertificate

// ErrNilListener is what Start returns on a Runner built by NewHTTPServerListener with a nil
// listener. It is httpserver.ErrNilListener.
var ErrNilListener = httpserver.ErrNilListener

// errHTTPStarted is what a second Start returns on an HTTP Runner.
var errHTTPStarted = errors.New("daemon: http runner already started")

// HTTPOption configures a Runner built by NewHTTPServer or NewHTTPServerListener.
type HTTPOption interface {
	applyHTTP(r *httpRunner)
}

func (o OrderOption) applyHTTP(r *httpRunner) { r.order = o.order }

// httpNameOption is the HTTPOption WithHTTPName builds.
type httpNameOption string

func (o httpNameOption) applyHTTP(r *httpRunner) { r.name = string(o) }

// WithHTTPName sets the Name of an HTTP Runner, which is "http" without it. It is not validated:
// New rejects a blank name, as it does for any Runner.
func WithHTTPName(name string) HTTPOption {
	return httpNameOption(name)
}

// NewHTTPServer returns a Runner that serves srv on srv.Addr, which Start binds. A failure to
// bind is a start failure, and the Runner is ready once the address is bound. An empty srv.Addr
// is ":http", as for http.Server.ListenAndServe.
//
// See NewHTTPServerListener for how the Runner serves and stops.
func NewHTTPServer(srv *http.Server, opts ...HTTPOption) Runner {
	return newHTTPRunner(srv, nil, false, opts)
}

// NewHTTPServerListener returns a Runner that serves srv on l, a listener the caller has already
// bound. Start does not bind: the Runner is ready as soon as it starts serving. Start does not
// call httpserver.CheckListener, so a caller serving plain HTTP on a listener it bound calls
// httpserver.CheckListener(ctx, srv, l, logger) first.
//
// The Runner is called "http" unless WithHTTPName names it, and has Order DefaultHTTPOrder unless
// WithOrder places it, so by default it starts last and is stopped first.
//
// Start sets srv.BaseContext, replacing any function already there, to return a context that
// carries the values of the Start context but not its cancellation or deadline. Every request
// context derives from it, so handlers keep running when the start phase ends. That context is
// cancelled only once the drain ends.
//
// Stop calls srv.Shutdown with its context: the server stops accepting, and requests in flight
// have until that context is done to finish. When it is done first, Stop closes the listener and
// every connection the server accepted that no handler hijacked, even while a hook such as
// ConnContext blocks net/http's accept loop, and calls srv.Close. It then cancels the base context
// so handlers that watch their request context return, and returns the context's error, which the
// Supervisor reports as ErrStopTimeout. A connection a handler hijacks, such as a WebSocket or another upgrade, belongs to
// the handler, which watches its request context or closes the connection itself. Done closes once
// Serve has returned and the drain has ended, cut short or not. l must unblock a blocked Accept
// when it is closed, as net.Listener requires; when it does not, Stop returns the context's error a
// short settle time after the context is done, while Serve keeps running in the background until
// that Accept returns.
//
// A server with a non-nil TLSConfig is served over TLS with srv.ServeTLS, and one with a nil
// TLSConfig over plain HTTP with srv.Serve; both are called Serve below. The TLSConfig carries the
// certificate: Start returns ErrNoCertificate, before binding, when it sets none of Certificates,
// GetCertificate and GetConfigForClient.
//
// After Stop has begun, Serve returning http.ErrServerClosed, or net.ErrClosed from the listener a
// timed-out Stop closes, is a clean exit and Err reports nil. Any other return from Serve, http.ErrServerClosed included when something other than Stop shut
// the server down, is the Runner's exit and Err reports it, but only when Serve returned before Stop
// began: a Shutdown or Close that races a Stop cannot be told from its drain and reads as a clean
// exit. A panic in Serve is recovered into a *PanicError, which becomes the Runner's Err.
//
// Serve takes l over and closes it when the server stops; a listener Start never served stays the
// caller's to close. A nil srv makes Start return ErrNilServer, and a nil l ErrNilListener.
//
// A socket-activated listener from systemd.Listeners can be passed as l. Closing it when the
// server stops is safe: systemd keeps its own copy of the socket, so connections queue for the
// next instance.
//
// Start may be called once: a second Start returns an error and changes nothing. Stop before Start
// returns nil and leaves the Runner never started: Done never closes, and a Start that follows
// neither binds nor serves and returns an error wrapping context.Canceled. The Supervisor stops a
// Runner whose Start is still pending when the start phase ends, so that Start, losing the race
// to Stop, reports the cancellation it was given rather than a failure.
func NewHTTPServerListener(srv *http.Server, l net.Listener, opts ...HTTPOption) Runner {
	return newHTTPRunner(srv, l, true, opts)
}

func newHTTPRunner(srv *http.Server, l net.Listener, supplied bool, opts []HTTPOption) *httpRunner {
	r := &httpRunner{
		name:        defaultHTTPName,
		order:       DefaultHTTPOrder,
		srv:         srv,
		listener:    l,
		useListener: supplied,
		done:        make(chan struct{}),
	}
	for _, opt := range opts {
		if opt != nil {
			opt.applyHTTP(r)
		}
	}
	return r
}

// httpRunner is the Runner NewHTTPServer and NewHTTPServerListener build. It serves through
// httpserver.Start or httpserver.StartListener and adds the Runner contract around the
// *httpserver.Running they return.
type httpRunner struct {
	name  string
	order int
	srv   *http.Server

	// listener is the listener the caller supplied; useListener is set when there is one, and
	// otherwise Start binds srv.Addr.
	listener    net.Listener
	useListener bool

	// done closes once the Running's Done has closed; err is written before it closes and read
	// only after.
	done chan struct{}
	err  error

	mu sync.Mutex
	// claimed is set by the first Start; only a Start that claims the Runner serves.
	claimed bool
	// stopped is set by Stop; a first Start after it neither binds nor serves.
	stopped bool
	// running is the server Start launched; it is nil until Start serves.
	running *httpserver.Running
}

// Name returns the name set by WithHTTPName, or "http".
func (r *httpRunner) Name() string { return r.name }

// Order returns the Order set by WithOrder, or DefaultHTTPOrder.
func (r *httpRunner) Order() int { return r.order }

// Start binds the listener when the Runner has none, launches Serve in a goroutine and returns
// nil. It returns an error when the server or listener is nil, when the server's TLSConfig has no
// certificate, when binding fails, or when the Runner was already started, and one wrapping
// context.Canceled when Stop came first.
func (r *httpRunner) Start(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.claimed {
		return fmt.Errorf("daemon: runner %q: %w", r.name, errHTTPStarted)
	}
	r.claimed = true
	if r.stopped {
		return stoppedBeforeStart(r.name)
	}

	var running *httpserver.Running
	var err error
	if r.useListener {
		running, err = httpserver.StartListener(ctx, r.srv, r.listener)
	} else {
		running, err = httpserver.Start(ctx, r.srv)
	}
	if err != nil {
		return fmt.Errorf("daemon: runner %q: %w", r.name, err)
	}
	r.running = running

	go func() {
		<-running.Done()
		r.err = r.exit(running.Err())
		close(r.done)
	}()
	return nil
}

// exit returns err as the Runner's Err: an *httpserver.PanicError becomes a *PanicError naming
// the Runner, so the Supervisor applies its panic policy to it.
func (r *httpRunner) exit(err error) error {
	var pe *httpserver.PanicError
	if errors.As(err, &pe) {
		return &PanicError{Runner: r.name, Value: pe.Value, Stack: pe.Stack}
	}
	return err
}

// Done is closed once Serve has returned and any drain Stop began has ended.
func (r *httpRunner) Done() <-chan struct{} { return r.done }

// Err returns why the Runner exited once Done is closed, and nil before.
func (r *httpRunner) Err() error {
	select {
	case <-r.done:
		return r.err
	default:
		return nil
	}
}

// Stop shuts the server down within ctx, closes the listener and every connection the server
// accepted but the hijacked ones when ctx is done first, then cancels the base context and waits
// for Serve to return. It returns ctx's error when the drain was cut short or
// Serve has not returned when ctx is done, which includes a blocking hook such as ConnContext
// keeping net/http from finishing: Stop returns at ctx's deadline, or a short settle time after it
// when the caller's listener does not unblock a blocked Accept on Close, while Serve may still run
// in the background. A second Stop waits for the first one's drain.
func (r *httpRunner) Stop(ctx context.Context) error {
	r.mu.Lock()
	r.stopped = true
	running := r.running
	r.mu.Unlock()
	if running == nil {
		return nil
	}
	if err := running.Stop(ctx); err != nil {
		return err
	}
	return r.wait(ctx)
}

// wait waits for Done to close, returning ctx's error when ctx is done first.
func (r *httpRunner) wait(ctx context.Context) error {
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
