package resilience_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"go.vipengele.org/resilience"
)

func TestRefusalAndConfigErrorAreDistinctUnderAs(t *testing.T) {
	t.Parallel()

	refusal := resilience.NewRefusal("breaker", resilience.ReasonCircuitOpen)
	config := resilience.NewConfigError("timeout", "WithClock", "clock is nil")

	tests := []struct {
		name        string
		err         error
		wantRefusal bool
		wantConfig  bool
	}{
		{"refusal", refusal, true, false},
		{"wrapped refusal", fmt.Errorf("calling: %w", refusal), true, false},
		{"config error", config, false, true},
		{"wrapped config error", fmt.Errorf("building: %w", config), false, true},
		{"plain error", errors.New("boom"), false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var re *resilience.RefusalError
			if got := errors.As(tt.err, &re); got != tt.wantRefusal {
				t.Errorf("errors.As(*RefusalError) = %v, want %v", got, tt.wantRefusal)
			}
			if tt.wantRefusal && (re.Policy != "breaker" || re.Reason != resilience.ReasonCircuitOpen) {
				t.Errorf("refusal = %+v, want policy breaker, reason %q", re, resilience.ReasonCircuitOpen)
			}

			var ce *resilience.ConfigError
			if got := errors.As(tt.err, &ce); got != tt.wantConfig {
				t.Errorf("errors.As(*ConfigError) = %v, want %v", got, tt.wantConfig)
			}
			if tt.wantConfig && (ce.Policy != "timeout" || ce.Option != "WithClock" || ce.Message != "clock is nil") {
				t.Errorf("config error = %+v, want policy timeout, option WithClock", ce)
			}
		})
	}
}

func TestOnlyATimeoutRefusalIsDeadlineExceeded(t *testing.T) {
	t.Parallel()

	tests := []struct {
		reason resilience.Reason
		want   bool
	}{
		{resilience.ReasonTimeout, true},
		{resilience.ReasonCircuitOpen, false},
		{resilience.ReasonRateLimit, false},
		{resilience.ReasonBulkheadFull, false},
		{resilience.ReasonBulkheadWait, false},
		{resilience.Reason("custom"), false},
	}
	for _, tt := range tests {
		t.Run(string(tt.reason), func(t *testing.T) {
			t.Parallel()

			err := resilience.NewRefusal("p", tt.reason)
			if got := errors.Is(err, context.DeadlineExceeded); got != tt.want {
				t.Errorf("errors.Is(err, DeadlineExceeded) = %v, want %v", got, tt.want)
			}
			if got := errors.Is(fmt.Errorf("wrapped: %w", err), context.DeadlineExceeded); got != tt.want {
				t.Errorf("errors.Is(wrapped, DeadlineExceeded) = %v, want %v", got, tt.want)
			}
			if errors.Is(err, context.Canceled) {
				t.Error("errors.Is(err, Canceled) = true, want false")
			}
		})
	}
}

func TestErrorMessagesNameThePolicy(t *testing.T) {
	t.Parallel()

	if got, want := resilience.NewRefusal("db", resilience.ReasonTimeout).Error(),
		"resilience: db refused the call: timeout"; got != want {
		t.Errorf("refusal message = %q, want %q", got, want)
	}
	if got, want := resilience.NewConfigError("db", "WithClock", "clock is nil").Error(),
		"resilience: db: invalid option WithClock: clock is nil"; got != want {
		t.Errorf("config error message = %q, want %q", got, want)
	}
}

func TestRefusalMessageAppendsOnlyNonZeroDetail(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		retryAfter time.Duration
		permits    int
		want       string
	}{
		{"none", 0, 0, "resilience: db refused the call: circuit open"},
		{"retry after", 3 * time.Second, 0, "resilience: db refused the call: circuit open, retry after 3s"},
		{"permits", 0, 5, "resilience: db refused the call: circuit open (5 permits)"},
		{"both", time.Minute, 2, "resilience: db refused the call: circuit open, retry after 1m0s (2 permits)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := resilience.NewRefusal("db", resilience.ReasonCircuitOpen)
			err.RetryAfter = tt.retryAfter
			err.Permits = tt.permits
			if got := err.Error(); got != tt.want {
				t.Errorf("Error() = %q, want %q", got, tt.want)
			}
		})
	}
}
