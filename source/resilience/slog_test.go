package resilience_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"go.vipengele.org/commons/logging"
	"go.vipengele.org/resilience"
)

// syncBuffer is a bytes.Buffer a handler can write from several goroutines.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) lines() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := strings.TrimSpace(b.buf.String())
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// textLogger returns a logger that writes every level, without the time, as text lines.
func textLogger(b *syncBuffer) *logging.Logger {
	return logging.Wrap(slog.NewTextHandler(b, &slog.HandlerOptions{
		Level: slog.LevelDebug,
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if len(groups) == 0 && a.Key == slog.TimeKey {
				return slog.Attr{}
			}
			return a
		},
	}), logging.HandlerOptions{})
}

func TestSlogListenerLevelsAndAttributes(t *testing.T) {
	t.Parallel()

	boom := errors.New("boom")
	tests := []struct {
		name  string
		event resilience.Event
		want  string
	}{
		{
			"attempt started",
			resilience.Event{Policy: "p", Kind: resilience.EventAttemptStarted, Attempt: resilience.Attempt{Number: 1}},
			`level=DEBUG msg="attempt started" policy=p attempt=1`,
		},
		{
			"attempt finished",
			resilience.Event{Policy: "p", Kind: resilience.EventAttemptFinished, Attempt: resilience.Attempt{Number: 2, Err: boom}, Err: boom},
			`level=DEBUG msg="attempt finished" policy=p attempt=2 err=boom`,
		},
		{
			"timeout",
			resilience.Event{Policy: "p", Kind: resilience.EventTimeout, Err: boom},
			`level=DEBUG msg=timeout policy=p err=boom`,
		},
		{
			"refused",
			resilience.Event{Policy: "p", Kind: resilience.EventRefused, Err: boom},
			`level=WARN msg=refused policy=p err=boom`,
		},
		{
			"retry",
			resilience.Event{Policy: "p", Kind: resilience.EventRetry, Attempt: resilience.Attempt{Number: 1, Err: boom}, Err: boom, Delay: 50 * time.Millisecond},
			`level=WARN msg=retry policy=p attempt=1 err=boom delay=50ms`,
		},
		{
			"circuit state",
			resilience.Event{Policy: "p", Kind: resilience.EventCircuitState, PreviousState: resilience.StateClosed, State: resilience.StateOpen},
			`level=WARN msg="circuit state" policy=p state=open previous_state=closed`,
		},
		{
			"rate limit waited",
			resilience.Event{Policy: "p", Kind: resilience.EventRateLimitWaited, Delay: time.Second},
			`level=WARN msg="rate limit waited" policy=p delay=1s`,
		},
		{
			"retry exhausted",
			resilience.Event{Policy: "p", Kind: resilience.EventRetryExhausted, Attempt: resilience.Attempt{Number: 3, Err: boom}, Err: boom},
			`level=ERROR msg="retry exhausted" policy=p attempt=3 err=boom`,
		},
		{
			"unknown kind",
			resilience.Event{Policy: "p", Kind: "something else"},
			`level=INFO msg="something else" policy=p`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var b syncBuffer
			resilience.SlogListener(textLogger(&b))(tt.event)
			got := b.lines()
			if len(got) != 1 || got[0] != tt.want {
				t.Errorf("logged %q, want one line %q", got, tt.want)
			}
		})
	}
}

func TestSlogListenerLogsNothingBelowTheLoggersLevel(t *testing.T) {
	t.Parallel()

	var b syncBuffer
	l := logging.Wrap(slog.NewTextHandler(&b, nil), logging.HandlerOptions{}) // Info and above
	listen := resilience.SlogListener(l)
	listen(resilience.Event{Policy: "p", Kind: resilience.EventAttemptStarted, Attempt: resilience.Attempt{Number: 1}})
	listen(resilience.Event{Policy: "p", Kind: resilience.EventRetryExhausted})

	got := b.lines()
	if len(got) != 1 || !strings.Contains(got[0], "level=ERROR") {
		t.Errorf("logged %q, want only the error line", got)
	}
}

// A nil logger writes to logging.Default, which writes through slog.Default. This test replaces
// slog.Default and does not run in parallel.
func TestSlogListenerWithANilLoggerUsesTheDefault(t *testing.T) {
	var b syncBuffer
	prev := slog.Default()
	slog.SetDefault(slog.New(textLogger(&b).Handler()))
	t.Cleanup(func() { slog.SetDefault(prev) })

	resilience.SlogListener(nil)(resilience.Event{Policy: "p", Kind: resilience.EventRefused})

	got := b.lines()
	want := `level=WARN msg=refused policy=p`
	if len(got) != 1 || got[0] != want {
		t.Errorf("logged %q, want one line %q", got, want)
	}
}

// A nil logger follows slog.Default per record, so a default installed after SlogListener returns
// receives the events. This test replaces slog.Default and does not run in parallel.
func TestSlogListenerWithANilLoggerFollowsADefaultInstalledLater(t *testing.T) {
	listen := resilience.SlogListener(nil)

	var b syncBuffer
	prev := slog.Default()
	slog.SetDefault(slog.New(textLogger(&b).Handler()))
	t.Cleanup(func() { slog.SetDefault(prev) })

	listen(resilience.Event{Policy: "p", Kind: resilience.EventRefused})

	got := b.lines()
	want := `level=WARN msg=refused policy=p`
	if len(got) != 1 || got[0] != want {
		t.Errorf("logged %q, want one line %q", got, want)
	}
}

func TestSlogListenerOnAPolicySetNamesEachPolicy(t *testing.T) {
	t.Parallel()

	var b syncBuffer
	set := mustSet(t,
		resilience.WithSetClock(newClock()),
		resilience.WithSetListener(resilience.SlogListener(textLogger(&b))),
	)

	backoff, err := resilience.FixedBackoff(time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"orders", "billing"} {
		p, err := resilience.Get[resilience.RetryConfig](set, name, func(c *resilience.RetryConfig) {
			c.MaxAttempts = 1
			c.Backoff = backoff
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := p.Do(context.Background(), func(context.Context) error { return nil }); err != nil {
			t.Fatal(err)
		}
	}

	want := []string{
		`level=DEBUG msg="attempt started" policy=orders/retry attempt=1`,
		`level=DEBUG msg="attempt finished" policy=orders/retry attempt=1`,
		`level=DEBUG msg="attempt started" policy=billing/retry attempt=1`,
		`level=DEBUG msg="attempt finished" policy=billing/retry attempt=1`,
	}
	got := b.lines()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("logged\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestSlogListenerIsSafeFromSeveralGoroutines(t *testing.T) {
	t.Parallel()

	var b syncBuffer
	listen := resilience.SlogListener(textLogger(&b))

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 10 {
				listen(resilience.Event{Policy: "p", Kind: resilience.EventRefused})
			}
		})
	}
	wg.Wait()

	if n := len(b.lines()); n != 80 {
		t.Errorf("logged %d lines, want 80", n)
	}
}
