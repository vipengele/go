package daemon_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"go.vipengele.org/cli/spec"
	"go.vipengele.org/cli/spec/paths"
	"go.vipengele.org/commons/execctx"
	"go.vipengele.org/daemon"
	"go.vipengele.org/host"
	"go.vipengele.org/httpserver"
	"go.vipengele.org/httpserver/health"
)

// idle is the work of a member with nothing to do but wait to be stopped.
func idle(ctx context.Context, report func(host.Status)) error {
	report(host.Running())
	<-ctx.Done()
	return ctx.Err()
}

// serve runs a daemon that is a Group of three members: a background worker at the default Order,
// an HTTP server at httpserver.DefaultHTTPOrder, and a client that starts once the server is ready,
// calls it, then asks for a restart. A requested restart is a clean exit, so serve returns nil for
// it. A main leaves out host.Secondary.
func serve(ctx context.Context) error {
	var lc net.ListenConfig
	l, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	url := "http://" + l.Addr().String() + "/"

	worker := host.NewService("worker", func(ctx context.Context, report func(host.Status)) error {
		report(host.Running())
		<-ctx.Done()
		fmt.Println("worker stopped")
		return ctx.Err()
	})

	srv := &http.Server{
		ReadHeaderTimeout: 5 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Println("handler:", r.Method, r.URL.Path)
			_, _ = io.WriteString(w, "hello")
		}),
	}
	server := httpserver.NewListenerService(srv, l)

	client := host.NewService("client", func(ctx context.Context, report func(host.Status)) error {
		report(host.Running())
		// The request is an operation of its own, so it runs as a unit of work with a Correlation ID.
		ctx, done := execctx.NewUnitOfWork(ctx)
		defer done()

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return err
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return err
		}
		body, err := io.ReadAll(resp.Body)
		if closeErr := resp.Body.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return err
		}
		fmt.Println("client got:", string(body))
		return daemon.ErrRestartRequired
	}, host.WithOrder(httpserver.DefaultHTTPOrder+1))

	h, err := host.New(host.Secondary())
	if err != nil {
		return err
	}
	h.Add(host.NewGroup("daemon", client, server, worker))

	err = h.Run(ctx)
	if daemon.RestartRequested(err) {
		fmt.Println("restart requested")
		return nil
	}
	return err
}

func Example() {
	// A daemon calls host.UseSignals to stop on SIGINT or SIGTERM; this one stops when the client
	// asks for a restart.
	fmt.Println("serve:", serve(context.Background()))
	// Output:
	// handler: GET /
	// client got: hello
	// worker stopped
	// restart requested
	// serve: <nil>
}

// exampleIdentity is the identity of the tool in the instance lock examples.
func exampleIdentity() spec.Identity {
	return spec.Identity{
		Name:      "demo",
		Owner:     "vipengele",
		Repo:      "demo",
		EnvPrefix: "DEMO",
		DirName:   "demo",
	}
}

// A program without a host.Host holds the instance lock itself for as long as it works.
func ExampleAcquireInstance() {
	in, err := daemon.AcquireInstance(exampleIdentity(), paths.Options{})
	if err != nil {
		var running *daemon.AlreadyRunningError
		if errors.As(err, &running) {
			fmt.Println("another instance holds", running.Path, "pid", running.PID)
			return
		}
		fmt.Println("instance lock:", err)
		return
	}
	defer in.Release()

	fmt.Println("running as the only instance; lock", in.Path())
}

// reloadable is a member that applies a new configuration without restarting.
type reloadable struct{ host.Service }

func (reloadable) Reload(_ context.Context, cfg string) error {
	fmt.Println("reloaded:", cfg)
	return nil
}

// noUpdate is the UpdateGuard of a build that no update installed. A daemon that updates itself
// passes a *selfupdate.Machine.
type noUpdate struct{}

func (noUpdate) Boot(context.Context) (bool, error) { return false, nil }

func (noUpdate) Confirm(context.Context) error { return nil }

func (noUpdate) UncountBoot(context.Context) error { return nil }

// A daemon adds the companions it needs and its members, as one Group. A program on cli/core passes
// UseReload a closure over its loader; this one stands in for it.
func Example_companions() {
	h, err := host.New()
	if err != nil {
		fmt.Println("new:", err)
		return
	}

	// Under the Windows service control manager the process reports as a service. It comes first, so
	// the service is stopped only once the lock is released.
	daemon.UseWindowsService(h)
	daemon.UseInstanceLock(h, exampleIdentity(), paths.Options{})
	host.UseSignals(h)
	daemon.UseReload(h, func(context.Context) (string, error) { return "config", nil })
	daemon.UseLifecycleLog(h)
	daemon.UseUpdateGuard(h, noUpdate{})
	daemon.UseHealth(h, health.New())
	// Under a Type=notify unit systemd is told when the daemon is ready and when it is stopping.
	daemon.UseSystemd(h)

	h.Add(host.NewGroup("daemon", reloadable{host.NewService("worker", idle)}))

	err = h.Run(context.Background())
	switch {
	case errors.Is(err, daemon.ErrAlreadyRunning):
		fmt.Println("already running:", err)
	case err != nil && !daemon.RestartRequested(err):
		fmt.Println("run:", err)
	}
}

// probe requests path on base and returns the status code and the body without its newline.
func probe(ctx context.Context, base, path string) (int, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
	if err != nil {
		return 0, "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, "", err
	}
	body, err := io.ReadAll(resp.Body)
	if closeErr := resp.Body.Close(); err == nil {
		err = closeErr
	}
	return resp.StatusCode, strings.TrimSpace(string(body)), err
}

// serveHealth runs a daemon whose HTTP server mounts the handler of its health.Health, probes it,
// and stops the daemon. The supervisor.ready check passes once the Host is ready, so the probe
// retries until /readyz answers 200.
func serveHealth(ctx context.Context) error {
	var lc net.ListenConfig
	l, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	base := "http://" + l.Addr().String()

	var dbUp atomic.Bool
	dbUp.Store(true)

	registry := health.New()
	err = registry.Add("database", func(context.Context) error {
		if !dbUp.Load() {
			return errors.New("connection refused")
		}
		return nil
	}, health.Readiness)
	if err != nil {
		return err
	}

	srv := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: registry.Handler()}
	h, err := host.New(host.Secondary())
	if err != nil {
		return err
	}
	daemon.UseHealth(h, registry)
	h.Add(host.NewGroup("daemon", httpserver.NewListenerService(srv, l)))

	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	runErr := make(chan error, 1)
	go func() { runErr <- h.Run(runCtx) }()

	probeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	show := func(path string) error {
		code, body, err := probe(probeCtx, base, path)
		if err != nil {
			return err
		}
		fmt.Println(path, code, body)
		return nil
	}

	for {
		code, _, err := probe(probeCtx, base, "/readyz")
		if err == nil && code == http.StatusOK {
			break
		}
		select {
		case <-probeCtx.Done():
			stop()
			return errors.Join(probeCtx.Err(), <-runErr)
		case <-time.After(5 * time.Millisecond):
		}
	}

	endpoints := []string{"/livez", "/readyz"}
	for _, path := range endpoints {
		if err := show(path); err != nil {
			stop()
			return errors.Join(err, <-runErr)
		}
	}

	// A failing readiness check takes the daemon out of traffic without failing liveness.
	dbUp.Store(false)
	for _, path := range endpoints {
		if err := show(path); err != nil {
			stop()
			return errors.Join(err, <-runErr)
		}
	}

	stop()
	return <-runErr
}

func ExampleUseHealth() {
	fmt.Println("serveHealth:", serveHealth(context.Background()))
	// Output:
	// /livez 200 ok
	// /readyz 200 ok
	// /livez 200 ok
	// /readyz 503 unready
	// serveHealth: <nil>
}
