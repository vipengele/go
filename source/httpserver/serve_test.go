package httpserver

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// listenLoopback binds an ephemeral port on the loopback interface.
func listenLoopback(t *testing.T) net.Listener {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l
}

// okServer is a server whose handler answers "ok".
func okServer() *http.Server {
	return &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }),
	}
}

// fetched is what a client request came to.
type fetched struct {
	body string
	err  error
}

// fetch requests url with client in the background.
func fetch(client *http.Client, url string) <-chan fetched {
	out := make(chan fetched, 1)
	go func() {
		resp, err := client.Get(url)
		if err != nil {
			out <- fetched{err: err}
			return
		}
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		out <- fetched{body: string(body), err: err}
	}()
	return out
}

// fetchPlain requests http://addr/ in the background.
func fetchPlain(addr string) <-chan fetched {
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	return fetch(client, "http://"+addr+"/")
}

func closed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// stopCleanly stops r with no deadline and fails the test unless Stop and Err report nil.
func stopCleanly(t *testing.T, r *Running) {
	t.Helper()
	if err := r.Stop(context.Background()); err != nil {
		t.Errorf("Stop = %v, want nil", err)
	}
	if !closed(r.Done()) {
		t.Error("Stop returned nil before Done closed")
		<-r.Done()
	}
	if err := r.Err(); err != nil {
		t.Errorf("Err = %v, want nil after Stop", err)
	}
}

// waitUntracked fails the test unless every connection r tracks is dropped within five seconds.
// net/http reports a closed connection to ConnState after it stops counting it, so the set empties
// shortly after Stop returns.
func waitUntracked(t *testing.T, r *Running) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		r.mu.Lock()
		n := len(r.conns)
		r.mu.Unlock()
		if n == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d connections still tracked once they closed or were hijacked", n)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// dial connects to l and closes the connection when the test ends.
func dial(t *testing.T, l net.Listener) net.Conn {
	t.Helper()
	c, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// wait fails the test unless ch receives within five seconds.
func wait[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		t.Fatalf("%s never happened", what)
		panic("unreachable")
	}
}

// holdingAfterFirst returns a ConnContext hook that passes the first connection and holds every
// later one, signalling entered, until release closes. net/http runs ConnContext in its accept
// loop, which Shutdown and Close both wait for.
func holdingAfterFirst(entered chan<- struct{}, release <-chan struct{}) func(context.Context, net.Conn) context.Context {
	var accepted atomic.Int32
	return func(ctx context.Context, _ net.Conn) context.Context {
		if accepted.Add(1) == 1 {
			return ctx
		}
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
		return ctx
	}
}

// blocking is a server whose handler reports each request's context on entered and answers "ok"
// once release closes, ignoring its context. shutdown closes once Shutdown has begun.
type blocking struct {
	srv      *http.Server
	entered  chan context.Context
	release  chan struct{}
	shutdown chan struct{}
}

func newBlocking() *blocking {
	b := &blocking{
		entered:  make(chan context.Context, 1),
		release:  make(chan struct{}),
		shutdown: make(chan struct{}),
	}
	b.srv = &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			b.entered <- req.Context()
			<-b.release
			_, _ = io.WriteString(w, "ok")
		}),
	}
	b.srv.RegisterOnShutdown(func() { close(b.shutdown) })
	return b
}

// ctxKey keys a value the tests put in a start context.
type ctxKey struct{}

func TestStartBindFailureIsAStartFailure(t *testing.T) {
	taken := listenLoopback(t)
	srv := okServer()
	srv.Addr = taken.Addr().String()

	r, err := Start(context.Background(), srv)
	if err == nil || r != nil {
		t.Fatalf("Start on a taken address = %v, %v, want a bind error and no Running", r, err)
	}
	if !strings.HasPrefix(err.Error(), "httpserver: ") {
		t.Errorf("Start = %q, want the httpserver prefix", err)
	}
	if err := Serve(context.Background(), srv, time.Second); err == nil {
		t.Error("Serve on a taken address = nil, want a bind error")
	}
}

func TestStartBindsItsAddress(t *testing.T) {
	srv := okServer()
	srv.Addr = "127.0.0.1:0"
	r, err := Start(context.Background(), srv)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if got := <-fetchPlain(r.Addr().String()); got.err != nil || got.body != "ok" {
		t.Errorf("response = %q, %v, want \"ok\"", got.body, got.err)
	}
	stopCleanly(t, r)
}

func TestStartListenerServesTheCallersListener(t *testing.T) {
	l := listenLoopback(t)
	r, err := StartListener(context.Background(), okServer(), l)
	if err != nil {
		t.Fatalf("StartListener: %v", err)
	}
	if r.Addr().String() != l.Addr().String() {
		t.Errorf("Addr = %v, want the listener's %v", r.Addr(), l.Addr())
	}
	if got := <-fetchPlain(l.Addr().String()); got.err != nil || got.body != "ok" {
		t.Errorf("response = %q, %v, want \"ok\"", got.body, got.err)
	}
	stopCleanly(t, r)
	waitUntracked(t, r)
	if err := l.Close(); err == nil {
		t.Error("the served listener is still open once the server stopped")
	}
}

func TestStartRejectsANilServerAndANilListener(t *testing.T) {
	ctx := context.Background()
	if _, err := Start(ctx, nil); !errors.Is(err, ErrNilServer) {
		t.Errorf("Start with a nil server = %v, want ErrNilServer", err)
	}
	if _, err := StartListener(ctx, nil, listenLoopback(t)); !errors.Is(err, ErrNilServer) {
		t.Errorf("StartListener with a nil server = %v, want ErrNilServer", err)
	}
	if _, err := StartListener(ctx, okServer(), nil); !errors.Is(err, ErrNilListener) {
		t.Errorf("StartListener with a nil listener = %v, want ErrNilListener", err)
	}
	if err := ServeListener(ctx, okServer(), nil, time.Second); !errors.Is(err, ErrNilListener) {
		t.Errorf("ServeListener with a nil listener = %v, want ErrNilListener", err)
	}
	for _, err := range []error{ErrNilServer, ErrNilListener, ErrNoCertificate, ErrDrainTimeout} {
		if !strings.HasPrefix(err.Error(), "httpserver: ") {
			t.Errorf("%q lacks the httpserver prefix", err)
		}
	}
}

// trusting returns a pool that trusts the self-signed cert.
func trusting(t *testing.T, cert tls.Certificate) *x509.CertPool {
	t.Helper()
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		t.Fatalf("ParseCertificate: %v", err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	return pool
}

func TestStartServesTLSWhenTheServerHasATLSConfig(t *testing.T) {
	cert := selfSignedCertificate(t, "localhost")
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.TLS == nil {
				_, _ = io.WriteString(w, "plain")
				return
			}
			_, _ = io.WriteString(w, "tls")
		}),
		TLSConfig: &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12},
	}
	l := listenLoopback(t)
	r, err := StartListener(context.Background(), srv, l)
	if err != nil {
		t.Fatalf("StartListener: %v", err)
	}

	client := &http.Client{Transport: &http.Transport{
		DisableKeepAlives: true,
		TLSClientConfig: &tls.Config{
			RootCAs:    trusting(t, cert),
			ServerName: "localhost",
			MinVersion: tls.VersionTLS12,
		},
	}}
	if got := <-fetch(client, "https://"+l.Addr().String()+"/"); got.err != nil || got.body != "tls" {
		t.Errorf("response over TLS = %q, %v, want \"tls\"", got.body, got.err)
	}
	if got := <-fetchPlain(l.Addr().String()); got.err == nil && got.body == "plain" {
		t.Error("plain HTTP request served by a server with a TLSConfig")
	}
	stopCleanly(t, r)
	waitUntracked(t, r)
}

func TestStartRefusesATLSConfigWithoutACertificate(t *testing.T) {
	cert := selfSignedCertificate(t, "localhost")
	getCertificate := func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return &cert, nil }
	getConfig := func(*tls.ClientHelloInfo) (*tls.Config, error) {
		return &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}, nil
	}
	for name, tc := range map[string]struct {
		config *tls.Config
		ok     bool
	}{
		"none":               {config: &tls.Config{MinVersion: tls.VersionTLS12}},
		"Certificates":       {config: &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}, ok: true},
		"GetCertificate":     {config: &tls.Config{GetCertificate: getCertificate, MinVersion: tls.VersionTLS12}, ok: true},
		"GetConfigForClient": {config: &tls.Config{GetConfigForClient: getConfig, MinVersion: tls.VersionTLS12}, ok: true},
	} {
		t.Run(name, func(t *testing.T) {
			l := listenLoopback(t)
			srv := &http.Server{Handler: http.NotFoundHandler(), TLSConfig: tc.config}
			r, err := StartListener(context.Background(), srv, l)
			if !tc.ok {
				if !errors.Is(err, ErrNoCertificate) || r != nil {
					t.Errorf("StartListener = %v, %v, want ErrNoCertificate and no Running", r, err)
				}
				if err := l.Close(); err != nil {
					t.Errorf("closing the listener a failed start never served = %v, want nil", err)
				}
				srv.Addr = "127.0.0.1:0"
				if _, err := Start(context.Background(), srv); !errors.Is(err, ErrNoCertificate) {
					t.Errorf("Start = %v, want ErrNoCertificate", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("StartListener = %v, want nil", err)
			}
			stopCleanly(t, r)
		})
	}
}

// panickingListener panics with value on Accept.
type panickingListener struct {
	net.Listener
	value any
}

func (p panickingListener) Accept() (net.Conn, error) { panic(p.value) }

func TestAPanicInServeIsThePanicError(t *testing.T) {
	cause := errors.New("accept exploded")
	r, err := StartListener(context.Background(), okServer(), panickingListener{Listener: listenLoopback(t), value: cause})
	if err != nil {
		t.Fatalf("StartListener: %v", err)
	}
	<-r.Done()
	var pe *PanicError
	if !errors.As(r.Err(), &pe) {
		t.Fatalf("Err = %v, want a *PanicError", r.Err())
	}
	if pe.Value != cause {
		t.Errorf("PanicError.Value = %v, want %v", pe.Value, cause)
	}
	if !strings.Contains(string(pe.Stack), "Accept") {
		t.Errorf("PanicError.Stack does not show the panicking Accept:\n%s", pe.Stack)
	}
	if !errors.Is(r.Err(), cause) {
		t.Errorf("Err = %v, want it to unwrap to the panic value", r.Err())
	}
	if err := r.Stop(context.Background()); err != nil {
		t.Errorf("Stop = %v, want nil", err)
	}
	if _, ok := r.Err().(*PanicError); !ok {
		t.Errorf("Err after Stop = %v, want the *PanicError", r.Err())
	}
}

func TestServeListenerDrainsWithinTheGrace(t *testing.T) {
	b := newBlocking()
	l := listenLoopback(t)
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), ctxKey{}, "start"))
	defer cancel()
	served := make(chan error, 1)
	go func() { served <- ServeListener(ctx, b.srv, l, time.Minute) }()

	resp := fetchPlain(l.Addr().String())
	reqCtx := <-b.entered
	if got := reqCtx.Value(ctxKey{}); got != "start" {
		t.Errorf("request context value = %v, want the start context's value", got)
	}

	cancel()
	<-b.shutdown
	if reqCtx.Err() != nil {
		t.Error("request context cancelled while the drain is in progress")
	}
	select {
	case err := <-served:
		t.Fatalf("ServeListener returned %v while a request is in flight", err)
	default:
	}

	close(b.release)
	if got := <-resp; got.err != nil || got.body != "ok" {
		t.Errorf("response = %q, %v, want \"ok\"", got.body, got.err)
	}
	if err := <-served; err != nil {
		t.Errorf("ServeListener = %v, want nil after a drain within the grace", err)
	}
	if reqCtx.Err() == nil {
		t.Error("base context still live once the drain has ended")
	}
}

func TestServeListenerClosesTheServerWhenTheGraceEndsFirst(t *testing.T) {
	b := newBlocking()
	t.Cleanup(func() { close(b.release) })
	l := listenLoopback(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	served := make(chan error, 1)
	go func() { served <- ServeListener(ctx, b.srv, l, 50*time.Millisecond) }()

	resp := fetchPlain(l.Addr().String())
	reqCtx := <-b.entered
	cancel()

	if err := <-served; !errors.Is(err, ErrDrainTimeout) {
		t.Errorf("ServeListener = %v, want ErrDrainTimeout", err)
	}
	if got := <-resp; got.err == nil {
		t.Errorf("response = %q, want the connection closed", got.body)
	}
	<-reqCtx.Done()
}

func TestServeListenerGraceBoundsStuckConnContext(t *testing.T) {
	l := listenLoopback(t)
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	reading := make(chan struct{}, 1)
	srv := &http.Server{
		Handler: http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
			reading <- struct{}{}
			_, _ = io.ReadAll(req.Body)
		}),
		ConnContext: holdingAfterFirst(entered, release),
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	served := make(chan error, 1)
	grace := 100 * time.Millisecond
	go func() { served <- ServeListener(ctx, srv, l, grace) }()

	waiting := dial(t, l)
	if _, err := io.WriteString(waiting, "POST / HTTP/1.1\r\nHost: localhost\r\nContent-Length: 10\r\n\r\n"); err != nil {
		t.Fatalf("Write: %v", err)
	}
	wait(t, reading, "the handler reading the body")
	held := dial(t, l)
	wait(t, entered, "ConnContext holding the second connection")

	cancel()
	select {
	case err := <-served:
		if !errors.Is(err, ErrDrainTimeout) {
			t.Errorf("ServeListener = %v, want ErrDrainTimeout", err)
		}
	case <-time.After(grace + 2*time.Second):
		t.Fatal("ServeListener still blocked after the grace")
	}

	// ConnContext still holds the accept loop, so only ServeListener can have closed these.
	for name, c := range map[string]net.Conn{"waiting for its body": waiting, "held in ConnContext": held} {
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		_, err := c.Read(make([]byte, 1))
		var ne net.Error
		if err == nil || errors.As(err, &ne) && ne.Timeout() {
			t.Errorf("read on the connection %s = %v, want it closed by the server", name, err)
		}
	}
}

// closeRecordingListener records that Close was called.
type closeRecordingListener struct {
	net.Listener
	closed atomic.Bool
}

func (c *closeRecordingListener) Close() error {
	c.closed.Store(true)
	return c.Listener.Close()
}

func TestStopClosesTheListenerBeforeItReturnsWhenItsContextEnded(t *testing.T) {
	l := &closeRecordingListener{Listener: listenLoopback(t)}
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	srv := okServer()
	srv.ConnContext = holdingAfterFirst(entered, release)
	r, err := StartListener(context.Background(), srv, l)
	if err != nil {
		t.Fatalf("StartListener: %v", err)
	}
	if got := <-fetchPlain(l.Addr().String()); got.err != nil {
		t.Fatalf("GET: %v", got.err)
	}
	dial(t, l)
	wait(t, entered, "ConnContext holding the second connection")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := r.Stop(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("Stop = %v, want context.Canceled", err)
	}
	if !l.closed.Load() {
		t.Error("the listener is still open once Stop returned")
	}
	if c, err := net.Dial("tcp", l.Addr().String()); err == nil {
		_ = c.Close()
		t.Error("a dial after Stop returned was accepted")
	}

	close(release)
	wait(t, r.Done(), "Done closing once ConnContext returned")
	if err := r.Err(); err != nil {
		t.Errorf("Err = %v, want nil after Stop", err)
	}
}

func TestAListenerClosedOnceStopBeganIsACleanExit(t *testing.T) {
	l := listenLoopback(t)
	r, err := StartListener(context.Background(), okServer(), l)
	if err != nil {
		t.Fatalf("StartListener: %v", err)
	}
	// A timed-out Stop closes the listener before its srv.Close marks the server closed, so
	// Serve can return the accept error instead of http.ErrServerClosed.
	r.mu.Lock()
	r.stopping = true
	r.mu.Unlock()
	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	<-r.served
	close(r.drained)
	<-r.Done()
	if err := r.Err(); err != nil {
		t.Errorf("Err = %v, want nil for net.ErrClosed once Stop began", err)
	}
}

func TestATimedOutStopLeavesAHijackedConnectionOpen(t *testing.T) {
	l := listenLoopback(t)
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	hijacked := make(chan net.Conn, 1)
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				return
			}
			hijacked <- conn
		}),
		ConnContext: holdingAfterFirst(entered, release),
	}
	r, err := StartListener(context.Background(), srv, l)
	if err != nil {
		t.Fatalf("StartListener: %v", err)
	}
	c := dial(t, l)
	if _, err := io.WriteString(c, "GET / HTTP/1.1\r\nHost: localhost\r\n\r\n"); err != nil {
		t.Fatalf("Write: %v", err)
	}
	conn := wait(t, hijacked, "the handler hijacking the connection")
	defer func() { _ = conn.Close() }()
	dial(t, l)
	wait(t, entered, "ConnContext holding the second connection")

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := r.Stop(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Stop = %v, want context.DeadlineExceeded", err)
	}
	if _, err := io.WriteString(conn, "x"); err != nil {
		t.Fatalf("write on the hijacked connection after Stop: %v", err)
	}
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	got := make([]byte, 1)
	if _, err := io.ReadFull(c, got); err != nil || string(got) != "x" {
		t.Errorf("read through the hijacked connection = %q, %v, want \"x\"", got, err)
	}
}

// stuckAcceptListener accepts a connection and then blocks in Accept, as a listener reading a PROXY
// header from a silent peer does, until release closes; its Close does not unblock that Accept.
// accepted receives once a connection is held. Once released, Accept closes the held connection and
// reports net.ErrClosed, unless later is set: it then returns the held connection, and every later
// Accept blocks, as it does on the next silent peer, until later closes.
type stuckAcceptListener struct {
	net.Listener
	accepted chan struct{}
	release  chan struct{}
	later    chan struct{}
	returned bool
}

func (s *stuckAcceptListener) Accept() (net.Conn, error) {
	if s.returned {
		<-s.later
		return nil, net.ErrClosed
	}
	c, err := s.Listener.Accept()
	if err != nil {
		return nil, err
	}
	select {
	case s.accepted <- struct{}{}:
	default:
	}
	<-s.release
	if s.later != nil {
		s.returned = true
		return c, nil
	}
	_ = c.Close()
	return nil, net.ErrClosed
}

func TestStopReturnsWhenTheCallersListenerIgnoresCloseInAccept(t *testing.T) {
	l := &stuckAcceptListener{
		Listener: listenLoopback(t),
		accepted: make(chan struct{}, 1),
		release:  make(chan struct{}),
	}
	release := sync.OnceFunc(func() { close(l.release) })
	t.Cleanup(release)
	r, err := StartListener(context.Background(), okServer(), l)
	if err != nil {
		t.Fatalf("StartListener: %v", err)
	}
	dial(t, l)
	wait(t, l.accepted, "Accept holding the peer")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	stopped := make(chan error, 1)
	go func() { stopped <- r.Stop(ctx) }()
	select {
	case err := <-stopped:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Stop = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Stop still blocked on an Accept the listener's Close does not unblock")
	}
	if closed(r.Done()) {
		t.Error("Done closed while Accept still blocks")
	}

	release()
	wait(t, r.Done(), "Done closing once Accept returned")
	if err := r.Err(); err != nil {
		t.Errorf("Err = %v, want nil after Stop", err)
	}
}

func TestAConnectionAcceptedAfterStopGaveUpIsClosedUnserved(t *testing.T) {
	l := &stuckAcceptListener{
		Listener: listenLoopback(t),
		accepted: make(chan struct{}, 1),
		release:  make(chan struct{}),
		later:    make(chan struct{}),
	}
	release := sync.OnceFunc(func() { close(l.release) })
	t.Cleanup(release)
	// The accept loop stays in Accept once it has taken the connection, as it would on the next
	// silent peer, so only Accept itself can keep net/http from serving that connection.
	t.Cleanup(func() { close(l.later) })
	var served atomic.Bool
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			served.Store(true)
			_, _ = io.WriteString(w, "ok")
		}),
	}
	r, err := StartListener(context.Background(), srv, l)
	if err != nil {
		t.Fatalf("StartListener: %v", err)
	}
	// The peer sends part of a request and no more: the server has no read timeout, so a connection
	// net/http took over would wait for the rest indefinitely.
	c := dial(t, l)
	if _, err := io.WriteString(c, "GET / HTTP/1.1\r\n"); err != nil {
		t.Fatalf("write request: %v", err)
	}
	wait(t, l.accepted, "Accept holding the peer")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	stopped := make(chan error, 1)
	go func() { stopped <- r.Stop(ctx) }()
	if err := wait(t, stopped, "Stop returning"); !errors.Is(err, context.Canceled) {
		t.Errorf("Stop = %v, want context.Canceled", err)
	}

	release()
	_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
	got, err := io.ReadAll(c)
	var ne net.Error
	if len(got) > 0 || (errors.As(err, &ne) && ne.Timeout()) {
		t.Errorf("read from the peer = %q, %v, want the connection closed unanswered", got, err)
	}
	if served.Load() {
		t.Error("handler ran for a connection accepted after Stop gave up")
	}
	wait(t, r.Done(), "Done closing once Accept reported the listener closed")
	if err := r.Err(); err != nil {
		t.Errorf("Err = %v, want nil after Stop", err)
	}
}

// temporaryError is a net.Error that net/http's accept loop retries after a backoff.
type temporaryError struct{}

func (temporaryError) Error() string   { return "temporary accept failure" }
func (temporaryError) Timeout() bool   { return false }
func (temporaryError) Temporary() bool { return true }

// backoffListener fails as many Accept calls as failures with a temporaryError and closes retrying
// once the last of them has returned. net/http sleeps 5ms after the first and doubles the sleep after
// each further one, so after the seventh the accept loop sleeps for 320ms.
type backoffListener struct {
	net.Listener
	failures int
	retrying chan struct{}
}

func (b *backoffListener) Accept() (net.Conn, error) {
	if b.failures > 0 {
		b.failures--
		if b.failures == 0 {
			close(b.retrying)
		}
		return nil, temporaryError{}
	}
	return b.Listener.Accept()
}

func TestStopWaitsForAnAcceptLoopInItsBackoff(t *testing.T) {
	l := &backoffListener{Listener: listenLoopback(t), failures: 7, retrying: make(chan struct{})}
	srv := okServer()
	srv.ErrorLog = log.New(io.Discard, "", 0)
	r, err := StartListener(context.Background(), srv, l)
	if err != nil {
		t.Fatalf("StartListener: %v", err)
	}
	wait(t, l.retrying, "the last temporary Accept error")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	stopped := make(chan error, 1)
	go func() { stopped <- r.Stop(ctx) }()
	if err := wait(t, stopped, "Stop returning"); err != nil {
		t.Errorf("Stop = %v, want nil once the accept loop left its backoff", err)
	}
	if !closed(r.Done()) {
		t.Error("Stop returned before Done closed")
	}
}

// backoffThenStuckListener fails as backoffListener does and then blocks in Accept until release
// closes, ignoring Close, as a listener reading a PROXY header from a silent peer does.
type backoffThenStuckListener struct {
	backoffListener
	release chan struct{}
}

func (b *backoffThenStuckListener) Accept() (net.Conn, error) {
	if b.failures > 0 {
		return b.backoffListener.Accept()
	}
	<-b.release
	return nil, net.ErrClosed
}

func TestStopAbandonsAnAcceptLoopThatEntersAStuckAcceptAfterItsBackoff(t *testing.T) {
	l := &backoffThenStuckListener{
		backoffListener: backoffListener{Listener: listenLoopback(t), failures: 7, retrying: make(chan struct{})},
		release:         make(chan struct{}),
	}
	release := sync.OnceFunc(func() { close(l.release) })
	t.Cleanup(release)
	srv := okServer()
	srv.ErrorLog = log.New(io.Discard, "", 0)
	r, err := StartListener(context.Background(), srv, l)
	if err != nil {
		t.Fatalf("StartListener: %v", err)
	}
	wait(t, l.retrying, "the last temporary Accept error")

	// The accept loop sleeps 320ms, longer than listenerCloseSettle, so the settle timer fires while
	// the loop is outside Accept and must be re-armed to fire again once the loop is inside it.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	stopped := make(chan error, 1)
	go func() { stopped <- r.Stop(ctx) }()
	select {
	case err := <-stopped:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Stop = %v, want context.Canceled", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Stop still blocked on an Accept entered after the settle timer first fired")
	}
	release()
	wait(t, r.Done(), "Done closing once Accept returned")
}

// closeReleasingConn releases the accept loop when it is closed and then outlasts the Close that
// shutdown started before closing it.
type closeReleasingConn struct {
	net.Conn
	release func()
}

func (c *closeReleasingConn) Close() error {
	c.release()
	time.Sleep(100 * time.Millisecond)
	return nil
}

func TestShutdownReportsACloseThatReturnedBeforeItGaveUpAsUnfinished(t *testing.T) {
	l := listenLoopback(t)
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	releaseOnce := sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseOnce)
	srv := okServer()
	srv.ConnContext = holdingAfterFirst(entered, release)
	r, err := StartListener(context.Background(), srv, l)
	if err != nil {
		t.Fatalf("StartListener: %v", err)
	}
	if got := <-fetchPlain(l.Addr().String()); got.err != nil {
		t.Fatalf("GET: %v", got.err)
	}
	dial(t, l)
	wait(t, entered, "ConnContext holding the second connection")
	r.mu.Lock()
	r.conns[&closeReleasingConn{release: releaseOnce}] = struct{}{}
	r.mu.Unlock()

	// Closing the tracked connection lets the accept loop exit, so Close has returned by the time
	// shutdown looks for its result, and shutdown still did not see Shutdown return.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	finished, err := r.shutdown(ctx)
	if finished {
		t.Error("shutdown reported Shutdown returned while ConnContext held the accept loop")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("shutdown = %v, want context.Canceled", err)
	}
	wait(t, r.Done(), "Done closing once the accept loop exited")
}

// lateDoneContext is a done context whose Done returns only once ready has closed and a further
// ten milliseconds have passed, so a select over it and another channel finds that channel ready
// too.
type lateDoneContext struct {
	context.Context
	ready <-chan struct{}
}

func (c lateDoneContext) Done() <-chan struct{} {
	<-c.ready
	time.Sleep(10 * time.Millisecond)
	return c.Context.Done()
}

func TestShutdownReportsAShutdownThatReturnedWhenItsContextEnded(t *testing.T) {
	l := listenLoopback(t)
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	// Shutdown of a server that never served returns nil at once, and Serve never returns and
	// never accepts, so the accept loop holds nothing and shutdown waits for Shutdown's result
	// whichever case its first select takes. That select picks between the two at random, so the
	// case is repeated until both are all but certain to have been taken.
	for range 64 {
		srv := &http.Server{}
		shutting := make(chan struct{})
		srv.RegisterOnShutdown(func() { close(shutting) })
		r := &Running{
			srv:    srv,
			l:      l,
			conns:  make(map[net.Conn]struct{}),
			served: make(chan struct{}),
			held:   make(chan struct{}),
		}
		finished, err := r.shutdown(lateDoneContext{Context: ended, ready: shutting})
		if !finished || err != nil {
			t.Fatalf("shutdown = %v, %v, want true, nil once Shutdown returned nil", finished, err)
		}
	}
}

func TestStopWithAnEndedContextReportsAnIdleServerStoppedCleanly(t *testing.T) {
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	// shutdown sees ctx done before Shutdown has run at all, most of the time; the case is
	// repeated so that it is all but certain to be taken.
	for range 32 {
		r, err := StartListener(context.Background(), okServer(), listenLoopback(t))
		if err != nil {
			t.Fatalf("StartListener: %v", err)
		}
		if err := r.Stop(ended); err != nil {
			t.Fatalf("Stop = %v, want nil for a server with no connection", err)
		}
		if !closed(r.Done()) {
			t.Fatal("Stop returned nil before Done closed")
		}
		if err := r.Err(); err != nil {
			t.Fatalf("Err = %v, want nil after Stop", err)
		}
	}
}

func TestServeListenerWithNoGraceReturnsNilForAnIdleServer(t *testing.T) {
	for range 32 {
		ctx, cancel := context.WithCancel(context.Background())
		served := make(chan error, 1)
		go func() { served <- ServeListener(ctx, okServer(), listenLoopback(t), 0) }()
		cancel()
		if err := wait(t, served, "ServeListener returning"); err != nil {
			t.Fatalf("ServeListener = %v, want nil for a server with no connection", err)
		}
	}
}

// closeOnceListener panics on a second Close.
type closeOnceListener struct {
	net.Listener
	closed atomic.Bool
}

func (c *closeOnceListener) Close() error {
	if !c.closed.CompareAndSwap(false, true) {
		panic("listener closed twice")
	}
	return c.Listener.Close()
}

func TestTheCallersListenerIsClosedOnce(t *testing.T) {
	t.Run("drained", func(t *testing.T) {
		l := &closeOnceListener{Listener: listenLoopback(t)}
		r, err := StartListener(context.Background(), okServer(), l)
		if err != nil {
			t.Fatalf("StartListener: %v", err)
		}
		if got := <-fetchPlain(l.Addr().String()); got.err != nil {
			t.Fatalf("GET: %v", got.err)
		}
		stopCleanly(t, r)
	})
	t.Run("cut short", func(t *testing.T) {
		l := &closeOnceListener{Listener: listenLoopback(t)}
		entered := make(chan struct{}, 1)
		release := make(chan struct{})
		srv := okServer()
		srv.ConnContext = holdingAfterFirst(entered, release)
		r, err := StartListener(context.Background(), srv, l)
		if err != nil {
			t.Fatalf("StartListener: %v", err)
		}
		if got := <-fetchPlain(l.Addr().String()); got.err != nil {
			t.Fatalf("GET: %v", got.err)
		}
		dial(t, l)
		wait(t, entered, "ConnContext holding the second connection")
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := r.Stop(ctx); !errors.Is(err, context.Canceled) {
			t.Errorf("Stop = %v, want context.Canceled", err)
		}
		close(release)
		wait(t, r.Done(), "Done closing once ConnContext returned")
		if !l.closed.Load() {
			t.Error("the listener is still open once Done closed")
		}
	})
}

func TestAConnectionOfACallersTLSListenerIsUntrackedOnceItCloses(t *testing.T) {
	cert := selfSignedCertificate(t, "localhost")
	config := &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	l := tls.NewListener(listenLoopback(t), config)
	r, err := StartListener(context.Background(), okServer(), l)
	if err != nil {
		t.Fatalf("StartListener: %v", err)
	}
	client := &http.Client{Transport: &http.Transport{
		DisableKeepAlives: true,
		TLSClientConfig: &tls.Config{
			RootCAs:    trusting(t, cert),
			ServerName: "localhost",
			MinVersion: tls.VersionTLS12,
		},
	}}
	for range 3 {
		if got := <-fetch(client, "https://"+l.Addr().String()+"/"); got.err != nil || got.body != "ok" {
			t.Fatalf("response over the caller's TLS listener = %q, %v, want \"ok\"", got.body, got.err)
		}
	}
	waitUntracked(t, r)
	stopCleanly(t, r)
}

func TestShutdownReportsAShutdownCutShortByItsContext(t *testing.T) {
	l := listenLoopback(t)
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	srv := okServer()
	srv.ConnContext = holdingAfterFirst(entered, release)
	r, err := StartListener(context.Background(), srv, l)
	if err != nil {
		t.Fatalf("StartListener: %v", err)
	}
	if got := <-fetchPlain(l.Addr().String()); got.err != nil {
		t.Fatalf("GET: %v", got.err)
	}
	dial(t, l)
	wait(t, entered, "ConnContext holding the second connection")

	// The hook holds the accept loop, so neither Shutdown nor Close returns and Serve keeps running.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	finished, err := r.shutdown(ctx)
	if finished {
		t.Error("shutdown reported Shutdown returned while ConnContext held the accept loop")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("shutdown = %v, want context.Canceled", err)
	}
	if closed(r.Done()) {
		t.Error("Done closed while ConnContext held the accept loop")
	}
}

func TestServeReturnsTheServeErrorWhenTheServerStopsOnItsOwn(t *testing.T) {
	srv := okServer()
	l := listenLoopback(t)
	served := make(chan error, 1)
	go func() { served <- ServeListener(context.Background(), srv, l, time.Second) }()
	if got := <-fetchPlain(l.Addr().String()); got.err != nil {
		t.Fatalf("GET: %v", got.err)
	}
	if err := srv.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := <-served; !errors.Is(err, http.ErrServerClosed) {
		t.Errorf("ServeListener = %v, want http.ErrServerClosed", err)
	}
}

func TestServeListenerDrainsTheConnectionsOfAServerThatStoppedOnItsOwn(t *testing.T) {
	entered := make(chan struct{})
	released := make(chan struct{})
	srv := &http.Server{Handler: http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
		close(entered)
		<-req.Context().Done()
		close(released)
	})}
	t.Cleanup(func() { _ = srv.Close() })
	l := listenLoopback(t)
	served := make(chan error, 1)
	go func() { served <- ServeListener(context.Background(), srv, l, 50*time.Millisecond) }()

	resp := fetchPlain(l.Addr().String())
	<-entered
	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	select {
	case err := <-served:
		if !errors.Is(err, net.ErrClosed) {
			t.Errorf("ServeListener = %v, want the serve error net.ErrClosed", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ServeListener did not return once its listener was closed")
	}
	select {
	case <-released:
	case <-time.After(5 * time.Second):
		t.Fatal("the request context is still live once ServeListener returned")
	}
	if got := <-resp; got.err == nil {
		t.Errorf("response = %q, want the connection closed", got.body)
	}
}

// closeErrListener closes its listener and then returns err from Close.
type closeErrListener struct {
	net.Listener
	err error
}

func (c closeErrListener) Close() error {
	_ = c.Listener.Close()
	return c.err
}

func TestServeListenerDrainErrorWithinTheGraceIsNotADrainTimeout(t *testing.T) {
	cause := errors.New("close failed")
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	l := listenLoopback(t)
	go func() {
		served <- ServeListener(ctx, okServer(), closeErrListener{Listener: l, err: cause}, time.Minute)
	}()
	if got := <-fetchPlain(l.Addr().String()); got.err != nil {
		t.Fatalf("GET: %v", got.err)
	}
	cancel()
	err := <-served
	if !errors.Is(err, cause) {
		t.Errorf("ServeListener = %v, want the listener's close error", err)
	}
	if errors.Is(err, ErrDrainTimeout) {
		t.Errorf("ServeListener = %v, want no ErrDrainTimeout when the grace has not run out", err)
	}
}

func TestServeListenerWithADrainErrorReturnsOnlyOnceServeExited(t *testing.T) {
	cause := errors.New("close failed")
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	// The listener's close error ends Stop without waiting for Serve, whose exit is published a
	// moment later by the goroutine serving the server. The race is repeated so that returning
	// without waiting for it is all but certain to be seen.
	for range 32 {
		l := listenLoopback(t)
		r, err := StartListener(context.Background(), okServer(), closeErrListener{Listener: l, err: cause})
		if err != nil {
			t.Fatalf("StartListener: %v", err)
		}
		if got := <-fetchPlain(l.Addr().String()); got.err != nil {
			t.Fatalf("GET: %v", got.err)
		}
		err = serveUntil(ended, r, time.Minute)
		if !errors.Is(err, cause) {
			t.Errorf("serveUntil = %v, want the listener's close error", err)
		}
		if !closed(r.Done()) {
			t.Fatal("serveUntil returned before the exit of Serve was published")
		}
	}
}

func TestDoneStaysOpenUntilTheDrainEnds(t *testing.T) {
	b := newBlocking()
	r, err := StartListener(context.Background(), b.srv, listenLoopback(t))
	if err != nil {
		t.Fatalf("StartListener: %v", err)
	}
	resp := fetchPlain(r.Addr().String())
	reqCtx := <-b.entered

	stopped := make(chan error, 1)
	go func() { stopped <- r.Stop(context.Background()) }()
	<-b.shutdown
	<-r.served
	select {
	case <-r.Done():
		t.Error("Done closed while the drain is in progress")
	case <-time.After(100 * time.Millisecond):
	}
	if reqCtx.Err() != nil {
		t.Error("request context cancelled while the drain is in progress")
	}

	close(b.release)
	if got := <-resp; got.err != nil || got.body != "ok" {
		t.Errorf("response = %q, %v, want \"ok\"", got.body, got.err)
	}
	if err := <-stopped; err != nil {
		t.Errorf("Stop = %v, want nil", err)
	}
	if !closed(r.Done()) {
		t.Error("Stop returned nil before Done closed")
	}
	if err := r.Err(); err != nil {
		t.Errorf("Err = %v, want nil after Stop", err)
	}
}

func TestStopCancelsTheRequestContextOfAHijackedConnection(t *testing.T) {
	entered := make(chan struct{})
	released := make(chan struct{})
	giveUp := make(chan struct{})
	t.Cleanup(func() { close(giveUp) })
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		close(entered)
		select {
		case <-req.Context().Done():
			close(released)
		case <-giveUp:
		}
	})}
	r, err := StartListener(context.Background(), srv, listenLoopback(t))
	if err != nil {
		t.Fatalf("StartListener: %v", err)
	}
	c, err := net.Dial("tcp", r.Addr().String())
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer func() { _ = c.Close() }()
	if _, err := io.WriteString(c, "GET / HTTP/1.1\r\nHost: localhost\r\n\r\n"); err != nil {
		t.Fatalf("Write: %v", err)
	}
	<-entered

	// The drain does not cover a hijacked connection, so Shutdown returns at once and only the
	// cancelled base context reaches the handler.
	stopCleanly(t, r)
	waitUntracked(t, r)
	select {
	case <-released:
	case <-time.After(5 * time.Second):
		t.Fatal("the request context of a hijacked connection is still live once Stop returned")
	}
}

func TestServeTLSFailureClosesTheListener(t *testing.T) {
	cert := selfSignedCertificate(t, "localhost")
	srv := &http.Server{
		Handler: http.NotFoundHandler(),
		// HTTP/2 refuses a TLS 1.2 suite list without an AES-128-GCM suite, so ServeTLS fails
		// before it serves l.
		TLSConfig: &tls.Config{
			Certificates: []tls.Certificate{cert},
			MinVersion:   tls.VersionTLS12,
			MaxVersion:   tls.VersionTLS12,
			CipherSuites: []uint16{tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384},
		},
	}
	l := listenLoopback(t)
	if err := ServeListener(context.Background(), srv, l, time.Second); err == nil {
		t.Fatal("ServeListener = nil, want the HTTP/2 setup error of ServeTLS")
	}
	rebound, err := net.Listen("tcp", l.Addr().String())
	if err != nil {
		t.Fatalf("binding the address of the failed server: %v, want the listener closed", err)
	}
	_ = rebound.Close()
}

func TestErrReportsACloseOnlyWhenStopDidNotCauseIt(t *testing.T) {
	stopped, err := StartListener(context.Background(), okServer(), listenLoopback(t))
	if err != nil {
		t.Fatalf("StartListener: %v", err)
	}
	if err := stopped.Err(); err != nil {
		t.Errorf("Err before Done = %v, want nil", err)
	}
	stopCleanly(t, stopped)
	if err := stopped.Stop(context.Background()); err != nil {
		t.Errorf("second Stop = %v, want nil", err)
	}

	srv := okServer()
	closedByOther, err := StartListener(context.Background(), srv, listenLoopback(t))
	if err != nil {
		t.Fatalf("StartListener: %v", err)
	}
	if err := srv.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	<-closedByOther.Done()
	if err := closedByOther.Err(); !errors.Is(err, http.ErrServerClosed) {
		t.Errorf("Err = %v, want http.ErrServerClosed", err)
	}
	if err := closedByOther.Stop(context.Background()); err != nil {
		t.Errorf("Stop = %v, want nil", err)
	}
	if err := closedByOther.Err(); !errors.Is(err, http.ErrServerClosed) {
		t.Errorf("Err after a late Stop = %v, want http.ErrServerClosed", err)
	}
}

func TestBuilderServeReturnsTheBuildErrorWithoutBinding(t *testing.T) {
	taken := listenLoopback(t)
	for name, b := range map[string]*Builder{
		"nil handler": New(nil).Addr(taken.Addr().String()),
		"nil logger":  New(builderHandler()).Addr(taken.Addr().String()).Logger(nil),
	} {
		t.Run(name, func(t *testing.T) {
			want := b.Serve(context.Background(), time.Second)
			_, built := b.Build(context.Background())
			if want == nil || !errors.Is(want, built) {
				t.Errorf("Serve = %v, want the Build error %v and no bind attempt", want, built)
			}
		})
	}
}

func TestBuilderServeServesUntilTheContextEnds(t *testing.T) {
	l := listenLoopback(t)
	addr := l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	served := make(chan error, 1)
	go func() {
		served <- New(builderHandler()).Addr(addr).AllowedHosts(addr).Serve(ctx, time.Second)
	}()
	var got fetched
	deadline := time.Now().Add(5 * time.Second)
	for {
		client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
		resp, err := client.Get("http://" + addr + "/")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				got.err = errors.New(resp.Status)
			}
			break
		}
		if time.Now().After(deadline) {
			got.err = err
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got.err != nil {
		t.Errorf("GET while serving: %v, want 200", got.err)
	}
	cancel()
	if err := <-served; err != nil {
		t.Errorf("Serve = %v, want nil once the context ends", err)
	}
}

func TestListenAddress(t *testing.T) {
	for addr, want := range map[string]string{"": ":http", ":0": ":0", "127.0.0.1:8080": "127.0.0.1:8080"} {
		if got := listenAddress(addr); got != want {
			t.Errorf("listenAddress(%q) = %q, want %q", addr, got, want)
		}
	}
}

func TestACallersConnStateSeesTheStatesTheTrackingAlsoSees(t *testing.T) {
	var states sync.Map
	srv := okServer()
	srv.ConnState = func(_ net.Conn, s http.ConnState) { states.Store(s, true) }
	r, err := StartListener(context.Background(), srv, listenLoopback(t))
	if err != nil {
		t.Fatalf("StartListener: %v", err)
	}
	if got := <-fetchPlain(r.Addr().String()); got.err != nil {
		t.Fatalf("fetch: %v", got.err)
	}
	stopCleanly(t, r)
	waitUntracked(t, r)
	for _, s := range []http.ConnState{http.StateNew, http.StateActive, http.StateClosed} {
		if _, ok := states.Load(s); !ok {
			t.Errorf("the callers ConnState never saw %v", s)
		}
	}
}

func TestACloseHeldOfAClosedHeldIsANoOp(t *testing.T) {
	r := &Running{held: make(chan struct{})}
	r.closeHeld()
	r.closeHeld()
	if !closed(r.held) {
		t.Error("held still open after closeHeld")
	}
}

func TestAConnectionAcceptedOnceStopExpiredEndsTheWaitForTheAcceptLoop(t *testing.T) {
	l := &stuckAcceptListener{
		Listener: listenLoopback(t),
		accepted: make(chan struct{}, 1),
		release:  make(chan struct{}),
		later:    make(chan struct{}),
	}
	release := sync.OnceFunc(func() { close(l.release) })
	t.Cleanup(release)
	t.Cleanup(func() { close(l.later) })
	r, err := StartListener(context.Background(), okServer(), l)
	if err != nil {
		t.Fatalf("StartListener: %v", err)
	}
	dial(t, l)
	wait(t, l.accepted, "Accept holding the peer")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	stopped := make(chan error, 1)
	go func() { stopped <- r.Stop(ctx) }()
	// Accept returns inside the settle time, after shutdown saw ctx end and before it abandons the loop.
	for {
		r.mu.Lock()
		expired := r.expired
		r.mu.Unlock()
		if expired {
			break
		}
		time.Sleep(time.Millisecond)
	}
	release()
	if err := wait(t, stopped, "Stop returning"); !errors.Is(err, context.Canceled) {
		t.Errorf("Stop = %v, want context.Canceled", err)
	}
	if !closed(r.held) {
		t.Error("held open, want the accepted connection to end the wait for the accept loop")
	}
}

// slowCloseConn, a pointer so that it is a usable map key, calls onClose when closed, then closes the connection a moment later.
type slowCloseConn struct {
	net.Conn
	onClose func()
}

func (c *slowCloseConn) Close() error {
	c.onClose()
	time.Sleep(50 * time.Millisecond)
	return c.Conn.Close()
}

type slowCloseListener struct {
	net.Listener
	onClose func()
}

func (l slowCloseListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &slowCloseConn{Conn: c, onClose: l.onClose}, nil
}

func TestStopJoinsTheCloseErrorOfACloseThatReturnedBeforeItDid(t *testing.T) {
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	releaseOnce := sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseOnce)
	srv := okServer()
	srv.ConnContext = func(ctx context.Context, _ net.Conn) context.Context {
		entered <- struct{}{}
		<-release
		return ctx
	}
	// Closing the connection ConnContext holds lets the accept loop, and so srv.Close, finish while
	// shutdown is still closing it.
	l := slowCloseListener{Listener: listenLoopback(t), onClose: releaseOnce}
	r, err := StartListener(context.Background(), srv, l)
	if err != nil {
		t.Fatalf("StartListener: %v", err)
	}
	dial(t, l)
	wait(t, entered, "ConnContext holding the connection")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := r.Stop(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("Stop = %v, want context.Canceled", err)
	}
	wait(t, r.Done(), "Done closing once the accept loop exited")
}

func TestASecondStopWaitsForTheFirstAndHonoursItsOwnContext(t *testing.T) {
	b := newBlocking()
	released := sync.OnceFunc(func() { close(b.release) })
	t.Cleanup(released)
	r, err := StartListener(context.Background(), b.srv, listenLoopback(t))
	if err != nil {
		t.Fatalf("StartListener: %v", err)
	}
	resp := fetchPlain(r.Addr().String())
	<-b.entered
	first := make(chan error, 1)
	go func() { first <- r.Stop(context.Background()) }()
	wait(t, b.shutdown, "the first Stop beginning its drain")

	short, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := r.Stop(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("second Stop = %v, want context.DeadlineExceeded", err)
	}

	second := make(chan error, 1)
	go func() { second <- r.Stop(context.Background()) }()
	released()
	if err := wait(t, first, "the first Stop returning"); err != nil {
		t.Errorf("first Stop = %v, want nil", err)
	}
	if err := wait(t, second, "the waiting Stop returning"); err != nil {
		t.Errorf("waiting Stop = %v, want nil", err)
	}
	if err := r.Stop(context.Background()); err != nil {
		t.Errorf("Stop of a stopped server = %v, want nil", err)
	}
	<-resp
}
