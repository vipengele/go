package daemon

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"go.vipengele.org/commons/logging"
)

func TestWithLoggerRejectsNil(t *testing.T) {
	if _, err := New([]Runner{&fakeRunner{"a"}}, WithLogger(nil)); err == nil {
		t.Fatal("New accepted a nil logger")
	}
}

func TestRunUsesTheConfiguredLogger(t *testing.T) {
	logger := logging.Discard()
	s, err := New([]Runner{&fakeRunner{"a"}}, WithLogger(logger))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_ = s.Run(ctx)
	if s.log != logger {
		t.Fatalf("Run resolved logger %p, want the configured %p", s.log, logger)
	}
}

func TestRunResolvesTheDefaultLoggerWhenItBegins(t *testing.T) {
	s, err := New([]Runner{&fakeRunner{"a"}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	prev := slog.Default()
	t.Cleanup(func() { slog.SetDefault(prev) })
	var buf bytes.Buffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_ = s.Run(ctx)
	s.log.Info("probe")
	if !strings.Contains(buf.String(), "probe") {
		t.Fatalf("Run resolved a logger that bypasses the default installed after New; output %q", buf.String())
	}
}
