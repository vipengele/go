package securityctx

import "testing"

func TestCallerAtBeyondTheStackIsEmpty(t *testing.T) {
	if got := callerAt(1 << 20); got != "" {
		t.Errorf("callerAt = %q, want empty", got)
	}
}
