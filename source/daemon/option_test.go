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

func TestRunFollowsTheDefaultLoggerInstalledAfterItBegins(t *testing.T) {
	s, err := New([]Runner{&fakeRunner{"a"}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	prev := slog.Default()
	t.Cleanup(func() { slog.SetDefault(prev) })
	var before, after bytes.Buffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&before, nil)))

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_ = s.Run(ctx)
	slog.SetDefault(slog.New(slog.NewTextHandler(&after, nil)))
	s.log.InfoContext(ctx, "probe")
	if !strings.Contains(after.String(), "probe") || strings.Contains(before.String(), "probe") {
		t.Fatalf("a default installed after Run began did not take the record; before %q, after %q",
			before.String(), after.String())
	}
}

func TestWithServiceNameRejectsInvalidName(t *testing.T) {
	if _, err := New([]Runner{newScripted("a")}, WithServiceName("bad name")); err == nil {
		t.Error("New with an invalid service name = nil error, want one")
	}
}
