package httpserver_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"go.vipengele.org/commons/logging"
	"go.vipengele.org/host"
	"go.vipengele.org/httpserver"
)

func loopback(t *testing.T) net.Listener {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l
}

func receiveWithin[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		t.Fatal("nothing received")
		panic("unreachable")
	}
}

// runHost runs a Host with s as its member until cancel is called, and sends what Run returns.
func runHost(t *testing.T, s host.Service, opts ...host.Option) (cancel context.CancelFunc, result <-chan error) {
	t.Helper()
	h, err := host.New(append([]host.Option{host.Secondary()}, opts...)...)
	if err != nil {
		t.Fatalf("host.New: %v", err)
	}
	h.Add(s)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	out := make(chan error, 1)
	go func() { out <- h.Run(ctx) }()
	return cancel, out
}

// request requests l's address in the background and sends the body or the error.
func request(l net.Listener) <-chan error {
	out := make(chan error, 1)
	go func() {
		client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
		resp, err := client.Get("http://" + l.Addr().String() + "/")
		if err == nil {
			defer func() { _ = resp.Body.Close() }()
			var body []byte
			body, err = io.ReadAll(resp.Body)
			if err == nil && string(body) != "ok" {
				err = errors.New("unexpected body " + string(body))
			}
		}
		out <- err
	}()
	return out
}

// held is a server whose handler reports on entered and answers "ok" once release closes.
// shutdown closes once Shutdown has begun.
func held() (srv *http.Server, entered, release, shutdown chan struct{}) {
	entered, release, shutdown = make(chan struct{}, 1), make(chan struct{}), make(chan struct{})
	srv = &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		entered <- struct{}{}
		<-release
		_, _ = io.WriteString(w, "ok")
	})}
	srv.RegisterOnShutdown(func() { close(shutdown) })
	return srv, entered, release, shutdown
}

func assertListenerClosed(t *testing.T, l net.Listener) {
	t.Helper()
	// A closed listener fails at once; an open one blocks until the deadline.
	_ = l.(*net.TCPListener).SetDeadline(time.Now().Add(time.Second))
	if _, err := l.Accept(); !errors.Is(err, net.ErrClosed) {
		t.Errorf("Accept = %v, want the listener closed", err)
	}
}

func TestServiceDrainsARequestInFlightWhenTheHostStops(t *testing.T) {
	srv, entered, release, shutdown := held()
	l := loopback(t)
	s := httpserver.NewListenerService(srv, l)
	cancel, result := runHost(t, s)

	response := request(l)
	receiveWithin(t, entered)
	cancel()
	receiveWithin(t, shutdown)
	select {
	case <-s.Done():
		t.Fatal("Done closed with a request in flight")
	default:
	}
	close(release)

	if err := receiveWithin(t, response); err != nil {
		t.Errorf("request = %v, want it answered", err)
	}
	if err := receiveWithin(t, result); err != nil {
		t.Errorf("Run = %v, want nil", err)
	}
	receiveWithin(t, s.Done())
	if err := s.Err(); err != nil {
		t.Errorf("Err = %v, want nil", err)
	}
}

func TestServiceClosesTheServerWhenTheGraceEndsFirst(t *testing.T) {
	srv, entered, release, _ := held()
	t.Cleanup(func() { close(release) })
	l := loopback(t)
	s := httpserver.NewListenerService(srv, l)
	cancel, result := runHost(t, s, host.WithGrace(50*time.Millisecond))

	response := request(l)
	receiveWithin(t, entered)
	cancel()

	if err := receiveWithin(t, result); !errors.Is(err, host.ErrStopTimeout) {
		t.Errorf("Run = %v, want ErrStopTimeout", err)
	}
	if err := receiveWithin(t, response); err == nil {
		t.Error("request answered, want the connection closed")
	}
	receiveWithin(t, s.Done())
}

func TestServiceBindFailureFailsRun(t *testing.T) {
	taken := loopback(t)
	s := httpserver.NewService(&http.Server{Addr: taken.Addr().String()})
	_, result := runHost(t, s)

	var op *net.OpError
	if err := receiveWithin(t, result); !errors.As(err, &op) {
		t.Errorf("Run = %v, want the bind error", err)
	}
	receiveWithin(t, s.Done())
}

func TestServiceServesItsAddressUntilStopped(t *testing.T) {
	s := httpserver.NewService(&http.Server{Addr: "127.0.0.1:0"})
	if err := s.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := s.Start(context.Background()); err == nil {
		t.Error("second Start = nil, want an error")
	}
	if err := s.Err(); err != nil {
		t.Errorf("Err = %v while serving, want nil", err)
	}
	if err := s.Stop(context.Background()); err != nil {
		t.Errorf("Stop = %v, want nil", err)
	}
	receiveWithin(t, s.Done())
	if err := s.Err(); err != nil {
		t.Errorf("Err = %v, want nil", err)
	}
}

func TestServiceExitingByItselfFailsRun(t *testing.T) {
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	})}
	l := loopback(t)
	_, result := runHost(t, httpserver.NewListenerService(srv, l))
	if err := receiveWithin(t, request(l)); err != nil {
		t.Fatalf("request = %v", err)
	}
	if err := srv.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	if err := receiveWithin(t, result); !errors.Is(err, http.ErrServerClosed) {
		t.Errorf("Run = %v, want http.ErrServerClosed", err)
	}
}

type panicking struct {
	net.Listener
	value any
}

func (p panicking) Accept() (net.Conn, error) { panic(p.value) }

func TestServicePanicIsAHostPanicError(t *testing.T) {
	cause := errors.New("accept exploded")
	s := httpserver.NewListenerService(&http.Server{}, panicking{Listener: loopback(t), value: cause}, httpserver.WithName("api"))
	_, result := runHost(t, s)

	err := receiveWithin(t, result)
	var pe *host.PanicError
	if !errors.As(err, &pe) {
		t.Fatalf("Run = %v, want a *host.PanicError", err)
	}
	if pe.Member != "api" || pe.Value != cause || len(pe.Stack) == 0 {
		t.Errorf("PanicError = %q, %v, %d bytes of stack", pe.Member, pe.Value, len(pe.Stack))
	}
}

type panickingAddr struct {
	net.Listener
	value any
}

func (p panickingAddr) Addr() net.Addr { panic(p.value) }

func TestServicePanicInStartIsNotACleanExit(t *testing.T) {
	cause := errors.New("addr exploded")
	s := httpserver.NewListenerService(&http.Server{}, panickingAddr{Listener: loopback(t), value: cause})
	func() {
		defer func() {
			if v := recover(); v != cause {
				t.Errorf("Start panicked with %v, want %v", v, cause)
			}
		}()
		_ = s.Start(context.Background())
	}()

	receiveWithin(t, s.Done())
	if s.Err() == nil {
		t.Error("Err = nil, want an error")
	}
}

func TestServiceStopWithoutStartReleasesTheListener(t *testing.T) {
	l := loopback(t)
	s := httpserver.NewListenerService(&http.Server{}, l)
	if err := s.Stop(context.Background()); err != nil {
		t.Fatalf("Stop = %v, want nil", err)
	}
	receiveWithin(t, s.Done())
	assertListenerClosed(t, l)
	if err := s.Start(context.Background()); !errors.Is(err, context.Canceled) {
		t.Errorf("Start after Stop = %v, want context.Canceled", err)
	}
}

func TestServiceStopAfterAFailedStartReleasesTheListener(t *testing.T) {
	l := loopback(t)
	s := httpserver.NewListenerService(nil, l)
	if err := s.Start(context.Background()); !errors.Is(err, httpserver.ErrNilServer) {
		t.Fatalf("Start = %v, want ErrNilServer", err)
	}
	receiveWithin(t, s.Done())
	if err := s.Stop(context.Background()); err != nil {
		t.Errorf("Stop = %v, want nil", err)
	}
	assertListenerClosed(t, l)
}

// slowAddr holds Start inside Addr, which it calls before it serves, until release closes.
type slowAddr struct {
	net.Listener
	entered, release chan struct{}
}

func (s slowAddr) Addr() net.Addr {
	s.entered <- struct{}{}
	<-s.release
	return s.Listener.Addr()
}

func TestServiceStopDuringStartLeavesNothingServing(t *testing.T) {
	l := loopback(t)
	slow := slowAddr{Listener: l, entered: make(chan struct{}, 1), release: make(chan struct{})}
	s := httpserver.NewListenerService(&http.Server{}, slow)
	started := make(chan error, 1)
	go func() { started <- s.Start(context.Background()) }()
	receiveWithin(t, slow.entered)

	done, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.Stop(done); !errors.Is(err, context.Canceled) {
		t.Errorf("Stop during Start = %v, want its context's error", err)
	}
	close(slow.release)

	if err := receiveWithin(t, started); !errors.Is(err, context.Canceled) {
		t.Errorf("Start = %v, want context.Canceled", err)
	}
	receiveWithin(t, s.Done())
	assertListenerClosed(t, l)
}

type failingClose struct {
	net.Listener
	err error
}

func (f failingClose) Close() error { return f.err }

func TestServiceStopReportsTheListenersCloseError(t *testing.T) {
	cause := errors.New("close failed")
	s := httpserver.NewListenerService(&http.Server{}, failingClose{Listener: loopback(t), err: cause})
	if err := s.Stop(context.Background()); !errors.Is(err, cause) {
		t.Errorf("Stop = %v, want the listener's close error", err)
	}
	receiveWithin(t, s.Done())
}

func TestServiceStopCancelsAPendingBind(t *testing.T) {
	looking := make(chan struct{}, 1)
	previous := net.DefaultResolver
	t.Cleanup(func() { net.DefaultResolver = previous })
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		select {
		case looking <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	s := httpserver.NewService(&http.Server{Addr: "pending.invalid:0"})
	started := make(chan error, 1)
	go func() { started <- s.Start(context.Background()) }()
	receiveWithin(t, looking)

	stopped := make(chan error, 1)
	go func() { stopped <- s.Stop(context.Background()) }()
	if err := receiveWithin(t, stopped); err != nil {
		t.Errorf("Stop = %v, want nil", err)
	}
	// A lookup that ran into the resolver's own timeout does not match context.Canceled.
	if err := receiveWithin(t, started); !errors.Is(err, context.Canceled) {
		t.Errorf("Start = %v, want context.Canceled", err)
	}
	receiveWithin(t, s.Done())
}

func TestServiceStopReturnsOnceItsContextEndsWhileServeIsHeld(t *testing.T) {
	// net/http runs ConnContext in its accept loop, so Serve cannot return before release closes.
	entered, release := make(chan struct{}, 1), make(chan struct{})
	free := sync.OnceFunc(func() { close(release) })
	t.Cleanup(free)
	srv := &http.Server{ConnContext: func(ctx context.Context, _ net.Conn) context.Context {
		entered <- struct{}{}
		<-release
		return ctx
	}}
	l := loopback(t)
	s := httpserver.NewListenerService(srv, l)
	if err := s.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	c, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	receiveWithin(t, entered)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	stopped := make(chan error, 1)
	go func() { stopped <- s.Stop(ctx) }()
	if err := receiveWithin(t, stopped); !errors.Is(err, context.Canceled) {
		t.Errorf("Stop = %v, want its context's error", err)
	}
	select {
	case <-s.Done():
		t.Error("Done closed while Serve is held")
	default:
	}
	free()
	receiveWithin(t, s.Done())
}

// heldExit is the error of an exit the Service is still reporting: errors.As, which the Service
// calls before it closes Done, signals entered and blocks until release closes.
type heldExit struct{ entered, release chan struct{} }

func (heldExit) Error() string { return "accept failed" }

func (e heldExit) As(any) bool {
	close(e.entered)
	<-e.release
	return false
}

type failingAccept struct {
	net.Listener
	err error
}

func (f failingAccept) Accept() (net.Conn, error) { return nil, f.err }

func TestServiceStopReturnsOnlyOnceDoneHasClosed(t *testing.T) {
	exit := heldExit{entered: make(chan struct{}), release: make(chan struct{})}
	s := httpserver.NewListenerService(&http.Server{}, failingAccept{Listener: loopback(t), err: exit})
	if err := s.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	receiveWithin(t, exit.entered)

	// The delay is the time a Stop that does not wait for Done has to return too early.
	time.AfterFunc(100*time.Millisecond, func() { close(exit.release) })
	if err := s.Stop(context.Background()); err != nil {
		t.Errorf("Stop = %v, want nil", err)
	}
	select {
	case <-s.Done():
	default:
		t.Error("Stop returned with Done open")
	}
}

func TestServiceNameAndOrder(t *testing.T) {
	for _, s := range []host.Service{
		httpserver.NewService(&http.Server{}),
		httpserver.NewListenerService(&http.Server{}, nil),
	} {
		if s.Name() != "http" {
			t.Errorf("Name = %q, want http", s.Name())
		}
		if o, ok := s.(host.Ordered); !ok || o.Order() != httpserver.DefaultHTTPOrder {
			t.Errorf("Service is not Ordered at DefaultHTTPOrder")
		}
	}
	if got := httpserver.NewService(&http.Server{}, httpserver.WithName("admin")).Name(); got != "admin" {
		t.Errorf("Name = %q, want admin", got)
	}
}

// onReady is closed when the Host reports that every member has started.
type onReady chan struct{}

func (r onReady) Observe(_ context.Context, e host.Event) {
	if e.Kind == host.EventReady {
		close(r)
	}
}

func TestHostedServerLogsRequestsToTheConfiguredLogger(t *testing.T) {
	var out bytes.Buffer
	ready := make(onReady)
	h, err := host.New(host.Secondary(), host.WithObserver(ready))
	if err != nil {
		t.Fatalf("host.New: %v", err)
	}
	h.ConfigureLogging(func(*host.Host) (*logging.Logger, error) {
		return logging.Wrap(slog.NewTextHandler(&out, nil), logging.HandlerOptions{}), nil
	})
	var srv *http.Server
	h.Configure(func(h *host.Host) (err error) {
		srv, err = httpserver.New(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "ok")
		})).HostedBy(h).Addr("127.0.0.1:0").Build(context.Background())
		return err
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- h.Run(ctx) }()
	receiveWithin(t, ready)

	srv.Handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "http://127.0.0.1/orders", nil))
	cancel()
	if err := receiveWithin(t, result); err != nil {
		t.Errorf("Run = %v, want nil", err)
	}
	if got := out.String(); !strings.Contains(got, "/orders") || !strings.Contains(got, "status=200") {
		t.Errorf("log = %q, want the request's record", got)
	}
}
