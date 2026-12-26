package telemetry

import (
	"context"
	"errors"
	"net"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"go.vipengele.org/commons/logging"
	"go.vipengele.org/host"
	telemetry "go.vipengele.org/telemetry/core"
)

// unreachableEndpoint returns the host:port of a closed local port.
func unreachableEndpoint(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatalf("close listener: %v", err)
	}
	return addr
}

func TestMemberStartAndStopReturnNilWithAnUnreachableCollector(t *testing.T) {
	for _, exporter := range []telemetry.Exporter{telemetry.ExporterOTLPGRPC, telemetry.ExporterOTLPHTTP} {
		t.Run(string(exporter), func(t *testing.T) {
			s := DefaultSettings()
			s.Enabled = true
			s.ServiceName = "telemetry-daemon-test"
			s.Exporter = exporter
			s.Endpoint = unreachableEndpoint(t)
			s.Insecure = true

			sunk := make(chan error, 16)
			res, err := Setup(t.Context(), s, logging.Discard(), WithErrorHandler(func(err error) {
				select {
				case sunk <- err:
				default:
				}
			}))
			if err != nil {
				t.Fatalf("Setup: %v", err)
			}
			r := res.member

			if err := r.Start(t.Context()); err != nil {
				t.Fatalf("Start = %v, want nil", err)
			}
			_, span := res.Telemetry().TracerProvider().Tracer("test").Start(t.Context(), "lost")
			span.End()

			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			if err := r.Stop(ctx); err != nil {
				t.Fatalf("Stop = %v, want nil", err)
			}
			select {
			case <-r.Done():
			default:
				t.Fatal("Done not closed after Stop returned")
			}
			if err := r.Err(); err != nil {
				t.Errorf("Err = %v, want nil", err)
			}
			select {
			case err := <-sunk:
				t.Logf("error handler received %v", err)
			case <-time.After(5 * time.Second):
				t.Error("error handler received no error for the failed export")
			}
		})
	}
}

func TestMemberIsACompanionOrderedFirstThatObserves(t *testing.T) {
	var m host.Service = newMember(nil, nil, nil)
	if c, ok := m.(host.Companion); !ok || !c.Companion() {
		t.Error("member is not a Companion")
	}
	if o, ok := m.(host.Ordered); !ok || o.Order() != host.OrderFirst {
		t.Error("member is not ordered host.OrderFirst")
	}
	if _, ok := m.(host.Observer); !ok {
		t.Error("member is not an Observer")
	}
	if got := m.Name(); got != "telemetry" {
		t.Errorf("Name = %q, want %q", got, "telemetry")
	}
}

// blockingWriter is a writer whose Write blocks until release is closed, as an export to a
// collector that accepts the connection and never answers does.
type blockingWriter struct{ release chan struct{} }

func (w *blockingWriter) Write(p []byte) (int, error) {
	<-w.release
	return len(p), nil
}

func TestMemberStopEndsBeforeTheGraceWhenTheFinalExportBlocks(t *testing.T) {
	w := &blockingWriter{release: make(chan struct{})}
	var sinkMu sync.Mutex
	var sunk []error

	// Only traces are exported, so the one shutdown step that blocks gets the whole time left and
	// only the margin keeps the shutdown inside the grace.
	s := stdoutSettings()
	s.Metrics = false
	s.Logs = false
	res, err := Setup(t.Context(), s, nil,
		WithTelemetryOptions(telemetry.WithWriter(w)),
		WithErrorHandler(func(err error) {
			sinkMu.Lock()
			defer sinkMu.Unlock()
			sunk = append(sunk, err)
		}))
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	// The shutdown goes on in the background past Stop; releasing the writer lets it finish, and
	// Shutdown, which is idempotent, waits for it.
	t.Cleanup(func() {
		close(w.release)
		if err := res.Telemetry().Shutdown(t.Context()); err != nil {
			t.Logf("Shutdown after release: %v", err)
		}
	})

	h, err := host.New(host.Secondary(), host.WithLogger(logging.Discard()), host.WithGrace(time.Second))
	if err != nil {
		t.Fatalf("host.New: %v", err)
	}
	res.Use(h)
	ready := make(chan struct{})
	h.Add(idle("work"), &recordingObserver{Service: idle("watch"), ready: ready})

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	errc := make(chan error, 1)
	go func() { errc <- h.Run(ctx) }()

	select {
	case <-ready:
	case err := <-errc:
		t.Fatalf("Run returned before ready: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("host not ready after 10s")
	}
	_, span := res.Telemetry().TracerProvider().Tracer("test").Start(t.Context(), "blocked")
	span.End()
	cancel()

	select {
	case err := <-errc:
		if err != nil {
			t.Fatalf("Run = %v, want nil", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return within 10s")
	}

	sinkMu.Lock()
	defer sinkMu.Unlock()
	if !slices.ContainsFunc(sunk, func(err error) bool { return errors.Is(err, context.DeadlineExceeded) }) {
		t.Errorf("error handler received %v, want the shutdown's deadline error", sunk)
	}
}

func TestWithShutdownMarginEndsBeforeTheDeadline(t *testing.T) {
	t.Run("no deadline", func(t *testing.T) {
		ctx, cancel := withShutdownMargin(t.Context())
		defer cancel()
		if _, ok := ctx.Deadline(); ok {
			t.Error("context has a deadline, want none")
		}
	})
	for _, tc := range []struct {
		name      string
		remaining time.Duration
		maxMargin time.Duration
	}{
		{"short", time.Second, 100 * time.Millisecond},
		{"long", time.Minute, shutdownMarginMax},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parent, cancelParent := context.WithTimeout(t.Context(), tc.remaining)
			defer cancelParent()
			want, _ := parent.Deadline()
			ctx, cancel := withShutdownMargin(parent)
			defer cancel()
			got, ok := ctx.Deadline()
			if !ok {
				t.Fatal("context has no deadline")
			}
			if margin := want.Sub(got); margin <= 0 || margin > tc.maxMargin {
				t.Errorf("margin = %v, want in (0, %v]", margin, tc.maxMargin)
			}
		})
	}
	t.Run("deadline passed", func(t *testing.T) {
		parent, cancelParent := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
		defer cancelParent()
		ctx, cancel := withShutdownMargin(parent)
		defer cancel()
		if ctx != parent {
			t.Error("context differs from its parent, want the parent")
		}
	})
	// The bubble's clock stands still, so the deadline is exactly now: no time remains.
	t.Run("deadline now", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			parent, cancelParent := context.WithDeadline(t.Context(), time.Now())
			defer cancelParent()
			ctx, cancel := withShutdownMargin(parent)
			defer cancel()
			if ctx != parent {
				t.Error("context differs from its parent, want the parent")
			}
		})
	})
}
