package httpserver

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"

	"go.vipengele.org/host"
)

// DefaultHTTPOrder is the Order of a Service built by NewService or NewListenerService. It is above
// the default Order of 0, so the server starts after the members it depends on and is stopped
// before them: it stops accepting requests while the work its handlers call is still running.
const DefaultHTTPOrder = 100

// ServiceOption configures a Service built by NewService or NewListenerService.
type ServiceOption func(*service)

// WithName sets the Name of the Service, which is "http" without it. It is not validated: the Host
// rejects a blank name.
func WithName(name string) ServiceOption {
	return func(s *service) { s.name = name }
}

// NewService returns a host.Service that serves srv on srv.Addr, which its Start binds as the
// function Start does: it is ready once the address is bound.
//
// The Service is called "http" unless WithName names it, and has Order DefaultHTTPOrder. The server
// is served and drained as StartListener and Running.Stop describe, Stop giving requests in flight
// until its context is done. Done closes once the server has exited, and also once a Start that did
// not serve has returned or a Stop has arrived before any Start. A panic in Serve makes Err return a
// *host.PanicError.
//
// Stop does not wait, past its context, for a Start that has not returned: it cancels the bind, and
// a server bound despite that is closed without a drain, with Start returning an error wrapping
// context.Canceled. Start may be called once, and not after Stop.
func NewService(srv *http.Server, opts ...ServiceOption) host.Service {
	return newService(srv, opts)
}

// NewListenerService is NewService for l, a listener the caller has already bound, which is served
// as StartListener does, without CheckListener. Stop closes l when it was never served. A Host stops
// only the members it started, so the caller closes l when Run returns before this Service was
// started.
func NewListenerService(srv *http.Server, l net.Listener, opts ...ServiceOption) host.Service {
	s := newService(srv, opts)
	s.useListener = true
	if l != nil {
		// Stop and the server both close l, and a caller's listener need not tolerate a second Close.
		s.listener = &onceCloseListener{Listener: l}
	}
	return s
}

func newService(srv *http.Server, opts []ServiceOption) *service {
	s := &service{name: "http", srv: srv, done: make(chan struct{})}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// service is the host.Service NewService and NewListenerService build.
type service struct {
	name string
	srv  *http.Server

	// useListener is set by NewListenerService; otherwise Start binds srv.Addr.
	useListener bool
	listener    net.Listener

	// done closes once; err is written before it closes and read only after.
	done chan struct{}
	err  error

	// mu guards the fields below. It is not held while binding, so that Stop honours its context.
	mu      sync.Mutex
	claimed bool
	stopped bool
	// cancel cancels the context a pending Start binds with.
	cancel context.CancelFunc
	// running is the server Start launched; it is nil until Start serves.
	running *Running
}

// Name returns the name set by WithName, or "http".
func (s *service) Name() string { return s.name }

// Order returns DefaultHTTPOrder.
func (s *service) Order() int { return DefaultHTTPOrder }

// Start serves the server and returns once its listener is bound.
func (s *service) Start(ctx context.Context) (err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	s.mu.Lock()
	if s.claimed {
		s.mu.Unlock()
		return errors.New("httpserver: service already started")
	}
	s.claimed = true
	stopped := s.stopped
	s.cancel = cancel
	s.mu.Unlock()
	if stopped {
		return stoppedBeforeStart()
	}

	var running *Running
	// A Start that serves nothing, by an error or a panic, has exited.
	defer func() {
		if running == nil {
			// With no error either, Start is unwinding from a panic or a Goexit: Err must not read as a
			// clean exit.
			if err == nil {
				err = errors.New("httpserver: Start did not return")
			}
			s.err = err
			close(s.done)
		}
	}()
	if s.useListener {
		running, err = StartListener(ctx, s.srv, s.listener)
	} else {
		running, err = Start(ctx, s.srv)
	}
	if err != nil {
		return err
	}
	go func() {
		<-running.Done()
		s.err = hostError(s.name, running.Err())
		close(s.done)
	}()

	s.mu.Lock()
	s.running = running
	stopped = s.stopped
	s.mu.Unlock()
	if stopped {
		// Stop found nothing to shut down. Nobody was told the server is ready, so it is closed
		// with a context already done, which drains nothing.
		closeNow, expire := context.WithCancel(context.WithoutCancel(ctx))
		expire()
		_ = running.Stop(closeNow)
		return stoppedBeforeStart()
	}
	return nil
}

// stoppedBeforeStart is what Start returns when Stop reached the Service first. It wraps
// context.Canceled, so the Host takes it as the end of the start phase, not a start failure.
func stoppedBeforeStart() error {
	return fmt.Errorf("httpserver: stopped before it started: %w", context.Canceled)
}

// hostError returns err, a *PanicError becoming a *host.PanicError naming the Service, so the Host
// applies its panic policy to it.
func hostError(name string, err error) error {
	var pe *PanicError
	if errors.As(err, &pe) {
		return &host.PanicError{Member: name, Value: pe.Value, Stack: pe.Stack}
	}
	return err
}

// Done is closed once the Service has exited.
func (s *service) Done() <-chan struct{} { return s.done }

// Err returns why the Service exited once Done is closed, and nil before.
func (s *service) Err() error {
	select {
	case <-s.done:
		return s.err
	default:
		return nil
	}
}

// Stop drains the server within ctx, as Running.Stop describes, and returns once Done has closed or
// ctx is done. It cancels a pending Start, and closes a listener that is not being served.
func (s *service) Stop(ctx context.Context) error {
	s.mu.Lock()
	if !s.claimed && !s.stopped {
		close(s.done)
	}
	s.stopped = true
	running, cancel := s.running, s.cancel
	s.mu.Unlock()

	if running != nil {
		err := running.Stop(ctx)
		if err == nil {
			// Serve has returned, so done closes without waiting on anything ctx should bound.
			<-s.done
		}
		return err
	}
	if cancel != nil {
		cancel()
	}
	var closeErr error
	if s.listener != nil {
		if err := s.listener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			closeErr = fmt.Errorf("httpserver: %w", err)
		}
	}
	return errors.Join(closeErr, s.wait(ctx))
}

// wait waits for done to close, returning ctx's error when ctx is done first.
func (s *service) wait(ctx context.Context) error {
	select {
	case <-s.done:
		return nil
	default:
	}
	select {
	case <-s.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
