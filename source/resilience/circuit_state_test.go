package resilience_test

import (
	"testing"

	"go.vipengele.org/resilience"
)

func TestStateString(t *testing.T) {
	t.Parallel()

	tests := []struct {
		state resilience.State
		want  string
	}{
		{"", "none"},
		{resilience.StateClosed, "closed"},
		{resilience.StateOpen, "open"},
		{resilience.StateHalfOpen, "half-open"},
		{resilience.StateForcedOpen, "forced-open"},
	}
	for _, tt := range tests {
		if got := tt.state.String(); got != tt.want {
			t.Errorf("State(%q).String() = %q, want %q", string(tt.state), got, tt.want)
		}
	}
}
