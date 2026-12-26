package daemontest

import (
	"context"
	"net"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"go.vipengele.org/host"
	"go.vipengele.org/httpserver"
)

// readHeaderTimeout bounds how long the server of a [Config.Handler] waits for request headers.
const readHeaderTimeout = 10 * time.Second

// Config describes the daemon [Start] runs.
type Config struct {
	// Handler, when set, is served on 127.0.0.1:0 by a Service of httpserver added after Services.
	Handler http.Handler
	// Services are the members the Host runs.
	Services []host.Service
	// Options are the Host's options. Start puts [host.Secondary] before them.
	Options []host.Option
	// Configure, when set, is called once with the Host before Services are added and before Run. It
	// adds the companions of the daemon under test, such as those of daemon.UseUpdateGuard and
	// daemon.UseReload, and may register any step of the Host. Members of [host.OrderFirst] that it
	// adds start before those of Services.
	Configure func(h *host.Host)
}

// Daemon is a [host.Host] that [Start] runs. It is safe for concurrent use.
type Daemon struct {
	addr string

	cancel     context.CancelFunc
	cancelOnce sync.Once

	done chan struct{}
	// err is Run's error; it is written before done closes.
	err error
}

// Start runs a [host.Secondary] Host over cfg's Services, plus an HTTP server serving cfg.Handler on
// 127.0.0.1:0 when Handler is set, and returns at [host.EventReady] or once Run has returned,
// whichever comes first. A Handler is therefore reachable at [Daemon.URL] as soon as Start returns,
// and what the companions of cfg.Configure do on being told of host.EventReady is done, such as
// health turning ready; a Confirm of daemon.UseUpdateGuard, which has a goroutine of its own, may
// still run. A Run that returns early does not fail the test: [Daemon.Done] is then closed and
// [Daemon.Err] reports why. A Host with a Task that does not complete never becomes ready, so Start
// does not return for one.
//
// Start learns of host.EventReady from a companion of its own, called "daemontest" and started last,
// which an Observer or Host.Members in the test sees too.
//
// A host.New error, or a failure to bind, fails the test. The test's cleanup calls [Service.Release]
// on each [*Service] among the Host's Members, those inside a [host.Group] and those cfg.Configure
// adds included, so an [IgnoreStop] Service does not hold the cleanup for the grace period, and then
// [Daemon.Stop]. Calling Stop in the test does not release the Services, so a test of the grace
// period observes [host.ErrStopTimeout].
func Start(t testing.TB, cfg Config) *Daemon {
	t.Helper()
	return start(t, cfg, &net.ListenConfig{})
}

// start is Start, binding the Handler's listener through lc.
func start(t testing.TB, cfg Config, lc *net.ListenConfig) *Daemon {
	t.Helper()

	services := slices.Clone(cfg.Services)
	d := &Daemon{done: make(chan struct{})}
	closeListener := func() {}
	if cfg.Handler != nil {
		l, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("daemontest: listen: %v", err)
		}
		closeListener = func() { _ = l.Close() }
		d.addr = l.Addr().String()
		srv := &http.Server{Handler: cfg.Handler, ReadHeaderTimeout: readHeaderTimeout}
		services = append(services, httpserver.NewListenerService(srv, l))
	}

	h, err := host.New(append([]host.Option{host.Secondary()}, cfg.Options...)...)
	if err != nil {
		closeListener()
		t.Fatalf("daemontest: host.New: %v", err)
	}
	if cfg.Configure != nil {
		cfg.Configure(h)
	}
	h.Add(services...)
	r := newReadiness()
	h.Add(r)

	ctx, cancel := context.WithCancel(context.Background())
	// Stop calls cancel through this closure rather than the stored func itself, so gosec's G118
	// sees the cancel func called in the function that creates it.
	d.cancel = func() { cancel() }
	go func() {
		d.err = h.Run(ctx)
		// A Host stops only the members it started, so a Run that ended earlier leaves the listener open.
		closeListener()
		close(d.done)
	}()

	t.Cleanup(func() {
		for _, s := range h.Members() {
			if ts, ok := s.(*Service); ok {
				ts.Release()
			}
		}
		_ = d.Stop()
	})

	select {
	case <-r.ready:
	case <-d.done:
	}
	return d
}

// readiness is the companion that tells Start of host.EventReady. The Host calls the members that
// are Observers in start order, after those of host.WithObserver, so one started last is told once
// every other companion has acted on the event.
type readiness struct {
	host.Service
	ready chan struct{}
}

func newReadiness() *readiness {
	return &readiness{
		Service: host.NewService("daemontest", func(ctx context.Context, report func(host.Status)) error {
			report(host.Running())
			<-ctx.Done()
			return nil
		}),
		ready: make(chan struct{}),
	}
}

// Companion returns true, so that the Host stops as it does without this member.
func (*readiness) Companion() bool { return true }

// Order returns host.OrderLast.
func (*readiness) Order() int { return host.OrderLast }

// Observe closes ready at host.EventReady, which comes once.
func (r *readiness) Observe(_ context.Context, e host.Event) {
	if e.Kind == host.EventReady {
		close(r.ready)
	}
}

// Addr returns the address the Handler is served on, "127.0.0.1:NNNN", or "" without a Handler.
func (d *Daemon) Addr() string { return d.addr }

// URL returns "http://" followed by [Daemon.Addr], or "" without a Handler.
func (d *Daemon) URL() string {
	if d.addr == "" {
		return ""
	}
	return "http://" + d.addr
}

// Done is closed once Run has returned.
func (d *Daemon) Done() <-chan struct{} { return d.done }

// Err returns Run's error once [Daemon.Done] is closed, and nil before.
func (d *Daemon) Err() error {
	select {
	case <-d.done:
		return d.err
	default:
		return nil
	}
}

// Stop cancels Run's context, waits for Run to return and returns Run's error. Every call returns
// the same error. Stop does not release any [Service].
func (d *Daemon) Stop() error {
	d.cancelOnce.Do(d.cancel)
	<-d.done
	return d.err
}
