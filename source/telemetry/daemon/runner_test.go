package daemon

import (
	"context"
	"math"
	"net"
	"testing"
	"time"

	"go.vipengele.org/commons/logging"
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

func TestRunnerStartAndStopReturnNilWithAnUnreachableCollector(t *testing.T) {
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
			r := res.Runners()[0]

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

func TestRunnerIsOrderedBeforeEveryOtherRunner(t *testing.T) {
	r := newRunner(nil, nil)
	if got := r.Order(); got != math.MinInt {
		t.Errorf("Order = %d, want math.MinInt", got)
	}
	if got := r.Name(); got != "telemetry" {
		t.Errorf("Name = %q, want %q", got, "telemetry")
	}
}
