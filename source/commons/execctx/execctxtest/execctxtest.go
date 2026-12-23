// Package execctxtest starts the static root of [go.vipengele.org/commons/execctx] for one test.
package execctxtest

import (
	"context"
	"testing"

	"go.vipengele.org/commons/execctx"
	"go.vipengele.org/commons/execctx/internal/roothook"
)

// Start starts the static root as [execctx.Start] does and resets it when t and its subtests
// complete. It fails t when the root cannot be started, and leaves a root that something else
// started as it is.
//
// The root is shared by the whole test binary, so a test that calls Start must not run in
// parallel with another that does.
func Start(t testing.TB, initialise func(context.Context) error, opts ...execctx.Option) {
	t.Helper()
	if err := execctx.Start(initialise, opts...); err != nil {
		t.Fatalf("execctxtest: start the root: %v", err)
	}
	t.Cleanup(roothook.Reset)
}
