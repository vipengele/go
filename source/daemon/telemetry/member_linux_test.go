package telemetry

import (
	"context"
	"strings"
	"testing"
	"time"

	"go.vipengele.org/commons/logging"
	"go.vipengele.org/host"
	telemetry "go.vipengele.org/telemetry/core"
)

// The host instrumentation looks this process up under HOST_PROC, so a HOST_PROC that is a mount
// without it makes the host metrics fail to register.
func TestHostRunsAndExportsRuntimeMetricsWhenTheHostMetricsFailToRegister(t *testing.T) {
	t.Setenv("HOST_PROC", "/sys")

	out := &lockedBuffer{}
	sunk := make(chan error, 16)
	res, err := Setup(t.Context(), stdoutSettings(), nil,
		WithTelemetryOptions(telemetry.WithWriter(out)),
		WithErrorHandler(func(err error) {
			select {
			case sunk <- err:
			default:
			}
		}))
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	h, err := host.New(host.Secondary(), host.WithLogger(logging.Discard()))
	if err != nil {
		t.Fatalf("host.New: %v", err)
	}
	res.Use(h)
	ready := make(chan struct{})
	h.Add(&recordingObserver{Service: idle("watch"), ready: ready})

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
	cancel()
	if err := <-errc; err != nil {
		t.Fatalf("Run = %v, want nil", err)
	}

	select {
	case err := <-sunk:
		if got := err.Error(); !strings.HasPrefix(got, "telemetry: host metrics: ") {
			t.Errorf("error handler received %q, want the host metrics error", got)
		}
	default:
		t.Fatal("error handler received nothing")
	}
	got := decodeStdout(t, out.Bytes())
	if !got.metrics["go.goroutine.count"] {
		t.Errorf("runtime metric go.goroutine.count not exported; got %v", got.metrics)
	}
	if got.metrics["system.memory.usage"] {
		t.Error("host metric system.memory.usage exported, want the host metrics unregistered")
	}
}
