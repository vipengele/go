package daemontest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"go.vipengele.org/commons/clock/clocktest"
	"go.vipengele.org/daemon"
	"go.vipengele.org/host"
	"go.vipengele.org/httpserver/health"
)

func ok() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "hello")
	})
}

func TestStartServesHandlerOnReturn(t *testing.T) {
	d := Start(t, Config{Handler: ok()})

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.URL()+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "hello" {
		t.Fatalf("body = %q, want hello", body)
	}
	if d.Addr() == "" || d.URL() != "http://"+d.Addr() {
		t.Fatalf("Addr = %q, URL = %q", d.Addr(), d.URL())
	}
}

func TestStartWithoutHandlerHasNoAddress(t *testing.T) {
	d := Start(t, Config{Services: []host.Service{NewService(t, "a")}})
	if d.Addr() != "" || d.URL() != "" {
		t.Fatalf("Addr = %q, URL = %q, want empty", d.Addr(), d.URL())
	}
}

// health turns ready on being told of host.EventReady, so a Start that returned before the companions
// were told would find /readyz failing.
func TestStartReturnsOnceTheCompanionsKnowTheHostIsReady(t *testing.T) {
	hl := health.New()
	d := Start(t, Config{
		Handler:   hl.Handler(),
		Configure: func(h *host.Host) { daemon.UseHealth(h, hl) },
	})

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.URL()+"/readyz", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/readyz = %d as Start returns, want 200", resp.StatusCode)
	}
}

func TestMembersOfConfigureAreAddedBeforeTheServices(t *testing.T) {
	boom := errors.New("boom")
	worker := NewService(t, "worker", Order(host.OrderFirst))
	d := Start(t, Config{
		Services: []host.Service{worker},
		Configure: func(h *host.Host) {
			h.Add(NewService(t, "first", Order(host.OrderFirst), FailStart(boom)))
		},
	})
	if err := d.Stop(); !errors.Is(err, boom) {
		t.Fatalf("Stop = %v, want %v", err, boom)
	}
	if got := worker.Calls(); len(got) != 0 {
		t.Errorf("Calls = %v, want none: the member of Configure starts first", got)
	}
}

func TestStopIsIdempotent(t *testing.T) {
	d := Start(t, Config{Handler: ok()})
	if err := d.Err(); err != nil {
		t.Fatalf("Err before stop = %v", err)
	}
	err1 := d.Stop()
	err2 := d.Stop()
	if err1 != nil || err2 != nil {
		t.Fatalf("Stop = %v, %v, want nil, nil", err1, err2)
	}
	select {
	case <-d.Done():
	default:
		t.Fatal("Done not closed after Stop")
	}
	if err := d.Err(); err != nil {
		t.Fatalf("Err = %v", err)
	}
}

func TestEarlyExitIsReportedByErr(t *testing.T) {
	boom := errors.New("boom")
	d := Start(t, Config{Services: []host.Service{NewService(t, "bad", FailStart(boom))}})
	select {
	case <-d.Done():
	default:
		t.Fatal("Done not closed after early exit")
	}
	if err := d.Err(); !errors.Is(err, boom) {
		t.Fatalf("Err = %v, want %v", err, boom)
	}
	if err := d.Stop(); !errors.Is(err, boom) {
		t.Fatalf("Stop = %v, want %v", err, boom)
	}
}

func TestADaemonWhoseTasksHaveCompletedStopsByItself(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		job := host.NewTask("job", func(context.Context) error { return nil })
		d := Start(t, Config{Services: []host.Service{job}})
		synctest.Wait()
		select {
		case <-d.Done():
		default:
			t.Error("the daemon still runs, want it stopped once its last Task has completed")
		}
		if err := d.Err(); err != nil {
			t.Errorf("Err = %v, want nil", err)
		}
	})
}

func TestStopObservesStopTimeout(t *testing.T) {
	const grace = 30 * time.Second
	clock := clocktest.New(time.Unix(0, 0))
	r := NewService(t, "stuck", IgnoreStop())
	d := Start(t, Config{
		Services: []host.Service{r},
		Options:  []host.Option{host.WithClock(clock), host.WithGrace(grace)},
	})

	stopped := make(chan error, 1)
	go func() { stopped <- d.Stop() }()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	select {
	case <-r.Stopped():
	case <-ctx.Done():
		t.Fatal("Stop never reached the service")
	}
	if err := awaitTimers(ctx, clock, 1); err != nil {
		t.Fatal(err)
	}
	clock.Advance(grace)

	select {
	case err := <-stopped:
		if !errors.Is(err, host.ErrStopTimeout) {
			t.Fatalf("Stop = %v, want ErrStopTimeout", err)
		}
	case <-ctx.Done():
		t.Fatal("Stop did not return after the grace period")
	}
}

func TestCleanupReleasesIgnoreStopServices(t *testing.T) {
	begin := time.Now()
	t.Run("sub", func(t *testing.T) {
		Start(t, Config{Services: []host.Service{NewService(t, "stuck", IgnoreStop())}})
	})
	if elapsed := time.Since(begin); elapsed > 5*time.Second {
		t.Fatalf("cleanup took %v, want far under the default grace", elapsed)
	}
}

// The clock is never advanced, so the grace period never expires and only a Release lets the
// cleanup return.
func TestCleanupReleasesIgnoreStopMembersBeyondConfigServices(t *testing.T) {
	stuck := func(t *testing.T) *Service { return NewService(t, "stuck", IgnoreStop()) }
	for name, member := range map[string]func(*testing.T) Config{
		"inside a Group": func(t *testing.T) Config {
			return Config{Services: []host.Service{host.NewGroup("group", stuck(t))}}
		},
		"added in Configure": func(t *testing.T) Config {
			s := stuck(t)
			return Config{Configure: func(h *host.Host) { h.Add(s) }}
		},
	} {
		t.Run(name, func(t *testing.T) {
			// Not newRecordingTB: its own cleanup would race with a cleanup that is still held.
			tb := &recordingTB{TB: t}
			cfg := member(t)
			cfg.Options = []host.Option{host.WithClock(clocktest.New(time.Unix(0, 0)))}
			Start(tb, cfg)

			cleaned := make(chan struct{})
			go func() {
				defer close(cleaned)
				tb.runCleanups()
			}()
			select {
			case <-cleaned:
			case <-time.After(5 * time.Second):
				t.Fatal("cleanup did not return: the service was not released")
			}
		})
	}
}

// recordingTB is a testing.TB that counts its Helper calls and holds the functions passed to
// Cleanup until runCleanups, which the test's own cleanup also calls.
type recordingTB struct {
	testing.TB
	helpers  int
	cleanups []func()
}

func newRecordingTB(t *testing.T) *recordingTB {
	tb := &recordingTB{TB: t}
	t.Cleanup(tb.runCleanups)
	return tb
}

func (r *recordingTB) Helper() {
	r.helpers++
	r.TB.Helper()
}

func (r *recordingTB) Cleanup(f func()) { r.cleanups = append(r.cleanups, f) }

// runCleanups runs the held cleanups, last-registered first, and forgets them.
func (r *recordingTB) runCleanups() {
	for len(r.cleanups) > 0 {
		f := r.cleanups[len(r.cleanups)-1]
		r.cleanups = r.cleanups[:len(r.cleanups)-1]
		f()
	}
}

// Start and start each mark themselves helpers, so a failure inside either is reported at the
// test's call to Start.
func TestStartAndStartAreHelpers(t *testing.T) {
	tb := newRecordingTB(t)
	Start(tb, Config{Handler: ok()})
	if tb.helpers != 2 {
		t.Fatalf("Helper called %d times, want 2: once by Start and once by start", tb.helpers)
	}
}

// fatalTB is a testing.TB whose Fatalf records the message and ends the calling goroutine, so a
// test can observe Start failing the test without failing itself.
type fatalTB struct {
	testing.TB
	fatal chan string
}

func (f *fatalTB) Fatalf(format string, args ...any) {
	f.fatal <- fmt.Sprintf(format, args...)
	runtime.Goexit()
}

// startFatal runs start with cfg and lc on a fatalTB and returns the message it fails with. It
// fails the test when start returns instead.
func startFatal(t *testing.T, cfg Config, lc *net.ListenConfig) string {
	t.Helper()
	tb := &fatalTB{TB: t, fatal: make(chan string, 1)}
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		start(tb, cfg, lc)
	}()
	<-exited
	select {
	case msg := <-tb.fatal:
		return msg
	default:
		t.Fatal("start returned, want it to fail the test")
		return ""
	}
}

func TestStartFailsTheTestWhenTheListenerCannotBind(t *testing.T) {
	refused := errors.New("refused")
	lc := &net.ListenConfig{Control: func(string, string, syscall.RawConn) error { return refused }}
	msg := startFatal(t, Config{Handler: ok()}, lc)
	if !strings.HasPrefix(msg, "daemontest: listen: ") || !strings.Contains(msg, refused.Error()) {
		t.Errorf("Fatalf message = %q, want a listen failure carrying %q", msg, refused)
	}
}

func TestStartClosesTheListenerAndFailsTheTestWhenNewFails(t *testing.T) {
	var conn syscall.RawConn
	lc := &net.ListenConfig{Control: func(_, _ string, c syscall.RawConn) error {
		conn = c
		return nil
	}}
	msg := startFatal(t, Config{Handler: ok(), Options: []host.Option{host.WithClock(nil)}}, lc)
	if !strings.HasPrefix(msg, "daemontest: host.New: ") {
		t.Errorf("Fatalf message = %q, want a host.New failure", msg)
	}
	// The listener's descriptor refuses every use once the listener is closed.
	if err := conn.Control(func(uintptr) {}); err == nil {
		t.Error("the listener is open after host.New failed, want it closed")
	}
}

func TestTheListenerIsClosedWhenTheServerNeverStarted(t *testing.T) {
	var conn syscall.RawConn
	lc := &net.ListenConfig{Control: func(_, _ string, c syscall.RawConn) error {
		conn = c
		return nil
	}}
	boom := errors.New("boom")
	d := start(t, Config{Handler: ok(), Services: []host.Service{NewService(t, "bad", FailStart(boom))}}, lc)
	if err := d.Stop(); !errors.Is(err, boom) {
		t.Fatalf("Stop = %v, want %v", err, boom)
	}
	if err := conn.Control(func(uintptr) {}); err == nil {
		t.Error("the listener is open after Run returned, want it closed")
	}
}
