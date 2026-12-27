package interrupt_test

import (
	"context"
	"testing"

	"go.vipengele.org/cli/core/internal/interrupt"
)

func TestHoldCallsTheHoldOfTheContext(t *testing.T) {
	held := false
	ctx := interrupt.With(t.Context(), func() func() {
		held = true
		return func() { held = false }
	})
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	release := interrupt.Hold(ctx)
	if !held {
		t.Error("Hold did not call the hold of the context")
	}
	release()
	if held {
		t.Error("release did not call the release of the hold")
	}
}

func TestHoldWithoutAHoldDoesNothing(t *testing.T) {
	interrupt.Hold(t.Context())()
}
