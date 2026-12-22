package postgres

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// dialWindow is how long a test waits after Connect for a background dial to reach the listener.
const dialWindow = 300 * time.Millisecond

// listen returns a URL pointing at a local listener and the number of connections it accepts.
func listen(t *testing.T) (string, *atomic.Int32) {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	var accepted atomic.Int32

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}

			accepted.Add(1)

			_ = conn.Close()
		}
	}()

	t.Cleanup(func() { _ = ln.Close() })

	url := fmt.Sprintf("postgres://app:listenersecret@%s/app?sslmode=disable", ln.Addr())

	return url, &accepted
}

func TestConnectWithFloorZeroDialsNothing(t *testing.T) {
	t.Parallel()

	for _, role := range []Role{Pooled, Direct} {
		t.Run(role.String(), func(t *testing.T) {
			t.Parallel()

			url, accepted := listen(t)
			cfg := Config{
				Direct:     url,
				PooledPool: PoolConfig{HealthCheckPeriod: 10 * time.Millisecond},
				DirectPool: PoolConfig{HealthCheckPeriod: 10 * time.Millisecond},
			}

			pool, err := Connect(t.Context(), cfg, role)
			if err != nil {
				t.Fatalf("Connect error = %v", err)
			}

			time.Sleep(dialWindow)
			pool.Close()

			if n := accepted.Load(); n != 0 {
				t.Fatalf("the listener accepted %d connections, want none", n)
			}
		})
	}
}

func TestConnectWithAFloorDialsInTheBackground(t *testing.T) {
	t.Parallel()

	url, accepted := listen(t)

	pool, err := Connect(t.Context(), Config{Direct: url, DirectPool: PoolConfig{MinConns: 1}}, Direct)
	if err != nil {
		t.Fatalf("Connect error = %v", err)
	}
	defer pool.Close()

	deadline := time.Now().Add(5 * time.Second)
	for accepted.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the listener accepted no connection, want the pool to dial to its floor")
		}

		time.Sleep(10 * time.Millisecond)
	}
}

func TestConnectRefusesAMissingRole(t *testing.T) {
	t.Parallel()

	pool, err := Connect(context.Background(), Config{Pooled: pooledURL}, Direct)
	if pool != nil {
		pool.Close()
	}

	assertConfigError(t, err, Direct, "Direct", pooledURL, "pooledsecret")
}

func TestConnectRefusesAnUnparsableURL(t *testing.T) {
	t.Parallel()

	raw := "postgres://app:hunter2secret@db.example:notaport/app"

	pool, err := Connect(context.Background(), Config{Direct: raw}, Pooled)
	if pool != nil {
		pool.Close()
	}

	assertConfigError(t, err, Pooled, "Direct", raw, "hunter2")

	var ce *ConfigError
	if errors.Unwrap(err) != nil || !errors.As(err, &ce) {
		t.Fatalf("error %v wraps another error, which can hold the URL", err)
	}
}

func TestConnectLogsTheRoleAndNotTheURL(t *testing.T) {
	t.Parallel()

	url, _ := listen(t)

	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	pool, err := Connect(t.Context(), Config{Direct: url, Logger: logger}, Pooled)
	if err != nil {
		t.Fatalf("Connect error = %v", err)
	}
	pool.Close()

	out := buf.String()
	if !strings.Contains(out, "role=pooled") {
		t.Fatalf("log %q does not name the role", out)
	}

	if strings.Contains(out, "listenersecret") {
		t.Fatalf("log %q holds the password", out)
	}
}

type nopTracer struct{}

func (nopTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (nopTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestWithQueryTracerSetsTheConnectionTracer(t *testing.T) {
	t.Parallel()

	pc, err := Config{Direct: "postgres://app:secret@localhost/app"}.poolConfig(Direct)
	if err != nil {
		t.Fatalf("poolConfig: %v", err)
	}

	if pc.ConnConfig.Tracer != nil {
		t.Fatalf("tracer without an option = %v, want nil", pc.ConnConfig.Tracer)
	}

	tracer := nopTracer{}
	WithQueryTracer(tracer)(pc)

	if pc.ConnConfig.Tracer != tracer {
		t.Errorf("tracer = %v, want %v", pc.ConnConfig.Tracer, tracer)
	}
}
