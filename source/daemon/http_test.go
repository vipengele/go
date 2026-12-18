package daemon

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// httpRun runs a Supervisor over runners in the background, with a stop context the test cancels
// to end the grace period.
type httpRun struct {
	cancelRun  context.CancelFunc
	cancelStop context.CancelFunc
	waiting    chan struct{}
	result     chan error
}

func startHTTPRun(t *testing.T, runners ...Runner) *httpRun {
	t.Helper()
	s, err := New(runners)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	h := &httpRun{waiting: make(chan struct{}, 16), result: make(chan error, 1)}
	stopCtx, cancelStop := context.WithCancel(context.Background())
	s.newStopContext = func(context.Context) (context.Context, context.CancelFunc) { return stopCtx, cancelStop }
	s.waiting = func() {
		select {
		case h.waiting <- struct{}{}:
		default:
		}
	}
	runCtx, cancelRun := context.WithCancel(context.WithValue(context.Background(), ctxKey{}, "run"))
	h.cancelRun, h.cancelStop = cancelRun, cancelStop
	go func() { h.result <- s.Run(runCtx) }()
	t.Cleanup(cancelRun)
	t.Cleanup(cancelStop)
	return h
}

// listen binds an ephemeral port on the loopback interface.
func listen(t *testing.T) net.Listener {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l
}

// blockingServer is an *http.Server whose handler reports each request on entered, with the
// request's context, and then waits for release before answering "ok", ignoring its context.
// shutdown closes once Shutdown has begun, and connCtx receives the context of each connection,
// which derives from the server's base context.
type blockingServer struct {
	srv      *http.Server
	entered  chan context.Context
	release  chan struct{}
	shutdown chan struct{}
	connCtx  chan context.Context
}

func newBlockingServer() *blockingServer {
	b := &blockingServer{
		entered:  make(chan context.Context, 1),
		release:  make(chan struct{}),
		shutdown: make(chan struct{}),
		connCtx:  make(chan context.Context, 1),
	}
	b.srv = &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			b.entered <- req.Context()
			<-b.release
			_, _ = io.WriteString(w, "ok")
		}),
		ConnContext: func(ctx context.Context, _ net.Conn) context.Context {
			b.connCtx <- ctx
			return ctx
		},
	}
	b.srv.RegisterOnShutdown(func() { close(b.shutdown) })
	return b
}

// response is what a client request came to.
type response struct {
	body string
	err  error
}

// get requests addr in the background.
func get(t *testing.T, addr string) <-chan response {
	t.Helper()
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	out := make(chan response, 1)
	go func() {
		resp, err := client.Get("http://" + addr + "/")
		if err != nil {
			out <- response{err: err}
			return
		}
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		out <- response{body: string(body), err: err}
	}()
	return out
}

func isDone(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return true
	default:
		return false
	}
}

func TestHTTPInFlightRequestFinishesDuringTheDrain(t *testing.T) {
	b := newBlockingServer()
	l := listen(t)
	r := NewHTTPServerListener(b.srv, l)
	run := startHTTPRun(t, r)
	<-run.waiting

	resp := get(t, l.Addr().String())
	reqCtx := <-b.entered
	connCtx := <-b.connCtx
	if got := reqCtx.Value(ctxKey{}); got != "run" {
		t.Errorf("request context value = %v, want the run context's value", got)
	}

	run.cancelRun()
	<-b.shutdown
	if isDone(connCtx) || isDone(reqCtx) {
		t.Error("base context cancelled while the drain is in progress")
	}
	select {
	case <-r.Done():
		t.Error("Done closed while a request is in flight")
	default:
	}

	close(b.release)
	if got := <-resp; got.err != nil || got.body != "ok" {
		t.Errorf("response = %q, %v, want \"ok\"", got.body, got.err)
	}
	if err := <-run.result; err != nil {
		t.Errorf("Run = %v, want nil", err)
	}
	<-r.Done()
	if !isDone(connCtx) {
		t.Error("base context still live once the drain has ended")
	}
	if err := r.Err(); err != nil {
		t.Errorf("Err = %v, want nil after Stop", err)
	}
}

func TestHTTPHandlerIgnoringItsContextIsClosedAtTheGrace(t *testing.T) {
	b := newBlockingServer()
	t.Cleanup(func() { close(b.release) })
	l := listen(t)
	r := NewHTTPServerListener(b.srv, l)
	run := startHTTPRun(t, r)
	<-run.waiting

	resp := get(t, l.Addr().String())
	reqCtx := <-b.entered
	run.cancelRun()
	<-b.shutdown
	if isDone(reqCtx) {
		t.Error("request context cancelled before the grace period ended")
	}
	run.cancelStop()

	err := <-run.result
	if !errors.Is(err, ErrStopTimeout) || !strings.Contains(err.Error(), `"http"`) {
		t.Errorf("Run = %v, want ErrStopTimeout naming http", err)
	}
	if got := <-resp; got.err == nil {
		t.Errorf("response = %q, want the connection closed", got.body)
	}
	<-reqCtx.Done()
	<-r.Done()
	if err := r.Err(); err != nil {
		t.Errorf("Err = %v, want nil after Stop", err)
	}
}

func TestHTTPStopReturnsTheContextErrorWhenTheDrainIsCutShort(t *testing.T) {
	b := newBlockingServer()
	t.Cleanup(func() { close(b.release) })
	l := listen(t)
	r := NewHTTPServerListener(b.srv, l)
	if err := r.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	_ = get(t, l.Addr().String())
	<-b.entered

	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan error, 1)
	go func() { stopped <- r.Stop(ctx) }()
	<-b.shutdown
	cancel()
	if err := <-stopped; !errors.Is(err, context.Canceled) {
		t.Errorf("Stop = %v, want context.Canceled", err)
	}
	<-r.Done()
}

// isClosed reports whether ch is closed.
func isClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// yields bounds how many times a test yields to let another goroutine reach a point the test
// cannot observe, before it concludes that the goroutine is not going to get there.
const yields = 10_000

func TestHTTPDoneClosesOnlyOnceTheDrainHasEnded(t *testing.T) {
	b := newBlockingServer()
	l := listen(t)
	r := NewHTTPServerListener(b.srv, l)
	if err := r.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	resp := get(t, l.Addr().String())
	<-b.entered
	connCtx := <-b.connCtx

	baseLiveAtDone := make(chan bool, 1)
	go func() {
		<-r.Done()
		baseLiveAtDone <- !isDone(connCtx)
	}()
	stopped := make(chan error, 1)
	go func() { stopped <- r.Stop(context.Background()) }()

	// Shutdown closes the listener before it runs its hooks, so Serve has returned or is about to.
	<-b.shutdown
	for range yields {
		if isClosed(r.Done()) {
			t.Error("Done closed while a request is in flight")
			break
		}
		runtime.Gosched()
	}

	close(b.release)
	if got := <-resp; got.err != nil || got.body != "ok" {
		t.Errorf("response = %q, %v, want \"ok\"", got.body, got.err)
	}
	if err := <-stopped; err != nil {
		t.Errorf("Stop = %v, want nil", err)
	}
	if <-baseLiveAtDone {
		t.Error("Done closed before the drain ended and the base context was cancelled")
	}
}

func TestHTTPBindFailureIsAStartFailure(t *testing.T) {
	taken := listen(t)
	srv := &http.Server{Addr: taken.Addr().String(), Handler: http.NotFoundHandler()}
	run := startHTTPRun(t, Func("worker", untilStopped), NewHTTPServer(srv))

	err := <-run.result
	if err == nil || !strings.Contains(err.Error(), `"http"`) {
		t.Errorf("Run = %v, want a start failure naming http", err)
	}
	if errors.Is(err, ErrStopTimeout) {
		t.Errorf("Run = %v, want no stop problem", err)
	}
}

func TestHTTPServerBindsItsAddress(t *testing.T) {
	srv := &http.Server{
		Addr:    "127.0.0.1:0",
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }),
	}
	r := NewHTTPServer(srv)
	if err := r.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if got := <-get(t, r.(*httpRunner).running.Addr().String()); got.err != nil || got.body != "ok" {
		t.Errorf("response = %q, %v, want \"ok\"", got.body, got.err)
	}
	if err := r.Stop(context.Background()); err != nil {
		t.Errorf("Stop = %v, want nil", err)
	}
	if !isClosed(r.Done()) {
		t.Error("Stop returned nil before Done closed")
		<-r.Done()
	}
	if err := r.Err(); err != nil {
		t.Errorf("Err = %v, want nil after Stop", err)
	}
}

func TestHTTPServerListenerServesTheCallersListener(t *testing.T) {
	l := listen(t)
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }),
	}
	r := NewHTTPServerListener(srv, l)
	if err := r.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if got := <-get(t, l.Addr().String()); got.err != nil || got.body != "ok" {
		t.Errorf("response = %q, %v, want \"ok\"", got.body, got.err)
	}
	if err := r.Stop(context.Background()); err != nil {
		t.Errorf("Stop = %v, want nil", err)
	}
	if !isClosed(r.Done()) {
		t.Error("Stop returned nil before Done closed")
		<-r.Done()
	}
	if err := r.Err(); err != nil {
		t.Errorf("Err = %v, want nil after Stop", err)
	}
}

func TestHTTPServerClosedWithoutStopIsAnExit(t *testing.T) {
	srv := &http.Server{Handler: http.NotFoundHandler()}
	r := NewHTTPServerListener(srv, listen(t))
	if err := r.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := srv.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	<-r.Done()
	if err := r.Err(); !errors.Is(err, http.ErrServerClosed) {
		t.Errorf("Err = %v, want http.ErrServerClosed", err)
	}
	if err := r.Stop(context.Background()); err != nil {
		t.Errorf("Stop = %v, want nil", err)
	}
}

func TestHTTPStartRejectsNilServerListenerAndASecondStart(t *testing.T) {
	ctx := context.Background()
	if err := NewHTTPServer(nil).Start(ctx); !errors.Is(err, ErrNilServer) {
		t.Errorf("Start with nil server = %v, want ErrNilServer", err)
	}
	if err := NewHTTPServerListener(nil, listen(t)).Start(ctx); !errors.Is(err, ErrNilServer) {
		t.Errorf("Start with nil server = %v, want ErrNilServer", err)
	}
	srv := &http.Server{Handler: http.NotFoundHandler()}
	if err := NewHTTPServerListener(srv, nil).Start(ctx); !errors.Is(err, ErrNilListener) {
		t.Errorf("Start with nil listener = %v, want ErrNilListener", err)
	}

	r := NewHTTPServerListener(srv, listen(t))
	if err := r.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := r.Start(ctx); !errors.Is(err, errHTTPStarted) {
		t.Errorf("second Start = %v, want errHTTPStarted", err)
	}
	if err := r.Stop(ctx); err != nil {
		t.Errorf("Stop = %v, want nil", err)
	}
	<-r.Done()

	unstarted := NewHTTPServerListener(&http.Server{}, listen(t))
	if err := unstarted.Stop(ctx); err != nil {
		t.Errorf("Stop before Start = %v, want nil", err)
	}
	if err := unstarted.Start(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("Start after Stop = %v, want context.Canceled", err)
	}
	if err := unstarted.Start(ctx); !errors.Is(err, errHTTPStarted) {
		t.Errorf("second Start after Stop = %v, want errHTTPStarted", err)
	}
}

func TestHTTPStopBeforeAPendingStartIsACleanCancellation(t *testing.T) {
	l := listen(t)
	r := newLateStart(NewHTTPServerListener(&http.Server{Handler: http.NotFoundHandler()}, l))
	run := startHTTPRun(t, r)
	<-r.entered
	run.cancelRun()
	if err := <-run.result; err != nil {
		t.Errorf("Run = %v, want nil", err)
	}
	select {
	case <-r.Done():
		t.Errorf("Done closed on a Runner stopped before Start")
	default:
	}
	if err := l.Close(); err != nil {
		t.Errorf("closing the listener a stopped Runner never served = %v, want nil", err)
	}
}

func TestHTTPNameAndOrderOptions(t *testing.T) {
	r := NewHTTPServer(&http.Server{})
	if r.Name() != "http" || orderOf(r) != DefaultHTTPOrder {
		t.Errorf("defaults = %q, %d, want \"http\", %d", r.Name(), orderOf(r), DefaultHTTPOrder)
	}
	r = NewHTTPServer(&http.Server{}, WithHTTPName("api"), WithOrder(-1), nil)
	if r.Name() != "api" || orderOf(r) != -1 {
		t.Errorf("options = %q, %d, want \"api\", -1", r.Name(), orderOf(r))
	}
}

// stopRecorder records the Runner's name when its Stop is called. It keeps the Runner's Order.
type stopRecorder struct {
	Runner
	record func(name string)
}

func (s *stopRecorder) Order() int { return orderOf(s.Runner) }

func (s *stopRecorder) Stop(ctx context.Context) error {
	s.record(s.Name())
	return s.Runner.Stop(ctx)
}

func TestHTTPStopsFirstByDefault(t *testing.T) {
	var mu sync.Mutex
	var stops []string
	record := func(name string) {
		mu.Lock()
		defer mu.Unlock()
		stops = append(stops, name)
	}

	srv := &http.Server{Handler: http.NotFoundHandler()}
	server := &stopRecorder{Runner: NewHTTPServerListener(srv, listen(t)), record: record}
	worker := Func("worker", func(ctx context.Context) error {
		<-ctx.Done()
		record("worker")
		return ctx.Err()
	})
	run := startHTTPRun(t, server, worker)
	<-run.waiting
	run.cancelRun()
	if err := <-run.result; err != nil {
		t.Errorf("Run = %v, want nil", err)
	}

	mu.Lock()
	defer mu.Unlock()
	checkOrder(t, "stop", stops, []string{"http", "worker"})
}

func TestHTTPErrIsNilUntilDoneCloses(t *testing.T) {
	r := NewHTTPServerListener(&http.Server{Handler: http.NotFoundHandler()}, listen(t))
	if err := r.Err(); err != nil {
		t.Errorf("Err before Start = %v, want nil", err)
	}
	if err := r.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if isClosed(r.Done()) {
		t.Fatal("Done closed before Stop")
	}
	if err := r.Err(); err != nil {
		t.Errorf("Err while serving = %v, want nil", err)
	}
	if err := r.Stop(context.Background()); err != nil {
		t.Errorf("Stop = %v, want nil", err)
	}
}

func TestHTTPSecondStopWaitsForTheFirstDrain(t *testing.T) {
	b := newBlockingServer()
	l := listen(t)
	r := NewHTTPServerListener(b.srv, l)
	if err := r.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	resp := get(t, l.Addr().String())
	<-b.entered

	first := make(chan error, 1)
	go func() { first <- r.Stop(context.Background()) }()
	<-b.shutdown

	expired, cancel := context.WithCancel(context.Background())
	cancel()
	if err := r.Stop(expired); !errors.Is(err, context.Canceled) {
		t.Errorf("second Stop with a done context during the drain = %v, want context.Canceled", err)
	}
	second := make(chan error, 1)
	go func() { second <- r.Stop(context.Background()) }()

	close(b.release)
	if got := <-resp; got.err != nil || got.body != "ok" {
		t.Errorf("response = %q, %v, want \"ok\"", got.body, got.err)
	}
	if err := <-second; err != nil {
		t.Errorf("second Stop = %v, want nil", err)
	}
	if !isClosed(r.Done()) {
		t.Error("second Stop returned nil before Done closed")
	}
	if err := <-first; err != nil {
		t.Errorf("first Stop = %v, want nil", err)
	}
}

// selfSigned returns a TLS certificate for 127.0.0.1 signed by its own key, and a pool that
// trusts it.
func selfSigned(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "daemon test"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		IPAddresses:           []net.IP{net.IPv4(127, 0, 0, 1)},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("CreateCertificate: %v", err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("ParseCertificate: %v", err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, pool
}

func TestHTTPServerWithATLSConfigServesTLS(t *testing.T) {
	cert, pool := selfSigned(t)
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
	l := listen(t)
	r := NewHTTPServerListener(srv, l)
	if err := r.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}

	client := &http.Client{Transport: &http.Transport{
		DisableKeepAlives: true,
		TLSClientConfig:   &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
	}}
	resp, err := client.Get("https://" + l.Addr().String() + "/")
	if err != nil {
		t.Fatalf("GET over TLS: %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil || string(body) != "tls" {
		t.Errorf("response = %q, %v, want \"tls\"", body, err)
	}
	if got := <-get(t, l.Addr().String()); got.err == nil && got.body == "plain" {
		t.Error("plain HTTP request served by a Runner whose server has a TLSConfig")
	}

	if err := r.Stop(context.Background()); err != nil {
		t.Errorf("Stop = %v, want nil", err)
	}
	<-r.Done()
	if err := r.Err(); err != nil {
		t.Errorf("Err = %v, want nil after Stop", err)
	}
}

func TestHTTPServerWithoutATLSConfigServesPlainHTTP(t *testing.T) {
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.TLS != nil {
				_, _ = io.WriteString(w, "tls")
				return
			}
			_, _ = io.WriteString(w, "plain")
		}),
	}
	l := listen(t)
	r := NewHTTPServerListener(srv, l)
	if err := r.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if got := <-get(t, l.Addr().String()); got.err != nil || got.body != "plain" {
		t.Errorf("response = %q, %v, want \"plain\"", got.body, got.err)
	}
	if err := r.Stop(context.Background()); err != nil {
		t.Errorf("Stop = %v, want nil", err)
	}
}

func TestHTTPTLSConfigWithoutACertificateIsAStartFailure(t *testing.T) {
	cert, _ := selfSigned(t)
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
			l := listen(t)
			r := NewHTTPServerListener(&http.Server{Handler: http.NotFoundHandler(), TLSConfig: tc.config}, l)
			err := r.Start(context.Background())
			if !tc.ok {
				if !errors.Is(err, ErrNoCertificate) {
					t.Errorf("Start = %v, want ErrNoCertificate", err)
				}
				if isClosed(r.Done()) {
					t.Error("Done closed on a Runner that failed to start")
				}
				if err := l.Close(); err != nil {
					t.Errorf("closing the listener a failed Start never served = %v, want nil", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Start = %v, want nil", err)
			}
			if err := r.Stop(context.Background()); err != nil {
				t.Errorf("Stop = %v, want nil", err)
			}
		})
	}
}

func TestHTTPTLSConfigWithoutACertificateFailsRun(t *testing.T) {
	srv := &http.Server{
		Addr:      "127.0.0.1:0",
		Handler:   http.NotFoundHandler(),
		TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12},
	}
	r := NewHTTPServer(srv)
	run := startHTTPRun(t, Func("worker", untilStopped), r)

	err := <-run.result
	if !errors.Is(err, ErrNoCertificate) || !strings.Contains(err.Error(), `"http"`) {
		t.Errorf("Run = %v, want ErrNoCertificate naming http", err)
	}
	if errors.Is(err, ErrStopTimeout) {
		t.Errorf("Run = %v, want no stop problem", err)
	}
	if running := r.(*httpRunner).running; running != nil {
		t.Errorf("served on %v, want no listener bound by a Start without a certificate", running.Addr())
	}
}

func TestHTTPCertificateCheckPrecedesBind(t *testing.T) {
	srv := &http.Server{
		Addr:      listen(t).Addr().String(),
		Handler:   http.NotFoundHandler(),
		TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12},
	}
	run := startHTTPRun(t, NewHTTPServer(srv))

	err := <-run.result
	var opErr *net.OpError
	if !errors.Is(err, ErrNoCertificate) || errors.As(err, &opErr) || strings.Contains(err.Error(), "address already in use") {
		t.Errorf("Run = %v, want ErrNoCertificate and no bind error", err)
	}
}

// panickingListener panics with value on Accept, which Serve calls on its own goroutine.
type panickingListener struct {
	net.Listener
	value any
}

func (p panickingListener) Accept() (net.Conn, error) { panic(p.value) }

func TestHTTPPanicInServeIsAPanicErrorNamingTheRunner(t *testing.T) {
	cause := errors.New("cause")
	for name, policy := range map[string]PanicPolicy{"fail": PanicFail, "isolate": PanicIsolate} {
		t.Run(name, func(t *testing.T) {
			srv := &http.Server{Handler: http.NotFoundHandler()}
			r := NewHTTPServerListener(srv, panickingListener{Listener: listen(t), value: cause})
			siblingCtx := make(chan context.Context, 1)
			sibling := Func("sibling", func(ctx context.Context) error {
				siblingCtx <- ctx
				<-ctx.Done()
				return ctx.Err()
			})
			s, err := New([]Runner{sibling, r}, WithPanicPolicy(policy))
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			waiting := make(chan struct{}, 16)
			s.waiting = func() {
				select {
				case waiting <- struct{}{}:
				default:
				}
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			result := make(chan error, 1)
			go func() { result <- s.Run(ctx) }()

			<-r.Done()
			var pe *PanicError
			if !errors.As(r.Err(), &pe) || pe.Runner != "http" || pe.Value != cause || len(pe.Stack) == 0 {
				t.Fatalf("Err = %#v, want a *PanicError naming http with the panic value and a stack", r.Err())
			}
			if policy == PanicIsolate {
				<-waiting
				<-waiting
				if err := (<-siblingCtx).Err(); err != nil {
					t.Errorf("sibling's context after the isolated panic = %v, want not done", err)
				}
				select {
				case err := <-result:
					t.Fatalf("Run returned %v after an isolated panic, want it to keep running", err)
				default:
				}
				cancel()
			}
			err = <-result
			if !errors.As(err, &pe) || pe.Runner != "http" || !errors.Is(err, cause) {
				t.Errorf("Run = %v, want the *PanicError of http", err)
			}
		})
	}
}
