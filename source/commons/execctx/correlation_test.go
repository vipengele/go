package execctx

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"
)

// starter starts a node from ctx, as Child does.
type starter func(ctx context.Context, opts ...Option) (context.Context, func())

// executed returns the starter of an execute function: the context is the one fn received, whose
// node is closed.
func executed(execute func(context.Context, func(context.Context) error, ...Option) error) starter {
	return func(ctx context.Context, opts ...Option) (context.Context, func()) {
		var got context.Context
		_ = execute(ctx, func(ctx context.Context) error {
			got = ctx
			return nil
		}, opts...)
		return got, func() {}
	}
}

// starters returns the functions that start a node beneath the one ctx holds.
func starters() map[string]starter {
	return map[string]starter{
		"Child":             Child,
		"Entry":             Entry,
		"Execute":           executed(Execute),
		"NewUnitOfWork":     NewUnitOfWork,
		"ExecuteUnitOfWork": executed(ExecuteUnitOfWork),
		"ContinueFrom": func(ctx context.Context, opts ...Option) (context.Context, func()) {
			return ContinueFrom(ctx, "a1", "op1", opts...)
		},
		"ContinueFrom nothing": func(ctx context.Context, opts ...Option) (context.Context, func()) {
			return ContinueFrom(ctx, "", "", opts...)
		},
	}
}

func TestHeaderNames(t *testing.T) {
	t.Parallel()
	got := []string{CorrelationIDHeader, UpstreamIDHeader, UpstreamServiceHeader}
	if want := "X-Correlation-Id X-Upstream-Id X-Upstream-Service"; strings.Join(got, " ") != want {
		t.Errorf("headers = %v, want %s", got, want)
	}
}

func TestChildSharesTheCorrelationIDOfItsParent(t *testing.T) {
	t.Parallel()
	unit, unitDone := NewUnitOfWork(t.Context())
	defer unitDone()
	want := CorrelationID(unit)

	for _, name := range []string{"Child", "Entry", "Execute"} {
		start := starters()[name]
		child, done := start(unit)
		defer done()
		grandchild, grandchildDone := start(child)
		defer grandchildDone()
		if a, b := CorrelationID(child), CorrelationID(grandchild); a != want || b != want {
			t.Errorf("%s: CorrelationID = %q, then %q, want %q", name, a, b, want)
		}

		bare, bareDone := start(t.Context())
		defer bareDone()
		beneath, beneathDone := start(bare)
		defer beneathDone()
		if a, b := CorrelationID(bare), CorrelationID(beneath); a != "" || b != "" {
			t.Errorf("%s with no operation above: CorrelationID = %q, then %q, want empty", name, a, b)
		}
	}
	if got := CorrelationID(t.Context()); got != "" {
		t.Errorf("CorrelationID(bare context) = %q, want empty", got)
	}
}

// Units of work started from one node, as requests under one base context are, share no ID with
// each other or with that node.
func TestUnitsOfWorkShareNoCorrelationID(t *testing.T) {
	t.Parallel()
	hex := regexp.MustCompile(`^[0-9a-f]{32}$`)
	base, baseDone := NewUnitOfWork(t.Context())
	defer baseDone()

	for _, name := range []string{"NewUnitOfWork", "ExecuteUnitOfWork", "ContinueFrom nothing"} {
		start := starters()[name]
		seen := map[string]bool{CorrelationID(base): true}
		for range 3 {
			ctx, done := start(base)
			defer done()
			id := CorrelationID(ctx)
			if !hex.MatchString(id) || seen[id] || id == ID(ctx) {
				t.Errorf("%s: CorrelationID = %q, want one of its own", name, id)
			}
			seen[id] = true
			if nodeFrom(ctx).parent != nodeFrom(base) {
				t.Errorf("%s: the node is not a child of ctx's node", name)
			}
		}
	}
}

func TestIsolatedHasNoCorrelationID(t *testing.T) {
	t.Parallel()
	unit, unitDone := NewUnitOfWork(t.Context())
	defer unitDone()
	for name, start := range map[string]starter{"Isolated": Isolated, "ExecuteIsolated": executed(ExecuteIsolated)} {
		ctx, done := start(unit)
		defer done()
		if got := CorrelationID(ctx); got != "" {
			t.Errorf("%s: CorrelationID = %q, want empty", name, got)
		}
	}
}

func TestContinueFromTakesEachIDIndependently(t *testing.T) {
	t.Parallel()
	base, baseDone := NewUnitOfWork(t.Context())
	defer baseDone()

	for _, upstream := range []string{"a1", "", "has space", strings.Repeat("a", 129)} {
		for _, correlation := range []string{"op1", "", "has space", strings.Repeat("a", 129)} {
			ctx, done := ContinueFrom(base, upstream, correlation)
			n := nodeFrom(ctx)

			parent := n.parent
			if upstream == "a1" {
				if !parent.remote || parent.id != "a1" || !parent.started.IsZero() || parent.entry != (entryPoint{}) {
					t.Errorf("ContinueFrom(%q, %q): parent = %q, remote %v, want the Remote parent a1", upstream, correlation, parent.id, parent.remote)
				}
				parent = parent.parent
			}
			if parent != nodeFrom(base) {
				t.Errorf("ContinueFrom(%q, %q) is not beneath ctx's node", upstream, correlation)
			}

			got := CorrelationID(ctx)
			if correlation == "op1" && got != "op1" {
				t.Errorf("ContinueFrom(%q, %q): CorrelationID = %q, want op1", upstream, correlation, got)
			}
			if correlation != "op1" && (len(got) != 32 || got == CorrelationID(base)) {
				t.Errorf("ContinueFrom(%q, %q): CorrelationID = %q, want a new one", upstream, correlation, got)
			}

			done()
			if !n.isClosed() || (n.parent.remote && !n.parent.isClosed()) || nodeFrom(base).isClosed() {
				t.Errorf("ContinueFrom(%q, %q): done must close the node and its Remote parent only", upstream, correlation)
			}
		}
	}
}

func TestStartersRecordTheirCallerAsEntryPoint(t *testing.T) {
	t.Parallel()
	var entries []entryPoint
	keep := func(ctx context.Context, done func()) {
		done()
		entries = append(entries, nodeFrom(ctx).entry)
	}
	keep(Child(t.Context()))
	keep(NewUnitOfWork(t.Context()))
	keep(ContinueFrom(t.Context(), "a1", "op1"))
	keep(ContinueFrom(t.Context(), "", ""))
	_ = ExecuteUnitOfWork(t.Context(), func(ctx context.Context) error {
		keep(ctx, func() {})
		return nil
	})
	for i, e := range entries {
		if !strings.HasSuffix(e.function, ".TestStartersRecordTheirCallerAsEntryPoint") {
			t.Errorf("entry point %d = %q, want this test", i, e.format())
		}
	}
}

func TestExecuteUnitOfWorkClosesAndReturnsFnError(t *testing.T) {
	t.Parallel()
	var n *node
	func() {
		defer func() { _ = recover() }()
		_ = ExecuteUnitOfWork(t.Context(), func(ctx context.Context) error {
			n = nodeFrom(ctx)
			panic("boom")
		})
	}()
	if !n.isClosed() {
		t.Error("node open after a panic in fn")
	}
	if err := ExecuteUnitOfWork(t.Context(), func(context.Context) error { return errFn }); !errors.Is(err, errFn) {
		t.Errorf("ExecuteUnitOfWork = %v, want %v", err, errFn)
	}
}
