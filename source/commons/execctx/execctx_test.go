package execctx

import (
	"context"
	"errors"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.vipengele.org/commons/clock"
	"go.vipengele.org/commons/clock/clocktest"
)

// readingClock is a clock whose Now reads a key from ctx, which holds the node being closed.
type readingClock struct {
	clock.Clock
	key Key[int]
	ctx context.Context
	at  time.Time
}

func (c *readingClock) Now() time.Time {
	if c.ctx != nil {
		c.key.Get(c.ctx)
	}
	return c.at
}

// countingClock counts the calls of Now.
type countingClock struct {
	clock.Clock
	reads atomic.Int32
}

func (c *countingClock) Now() time.Time {
	c.reads.Add(1)
	return c.Clock.Now()
}

func TestEndReadsClockOutsideNodeLock(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	c := &readingClock{key: NewKey[int]("execctx.test.reading"), at: at}
	ctx, done := Entry(t.Context(), WithClock(c))
	c.ctx = ctx
	n := nodeFrom(ctx)

	finished := make(chan struct{})
	go func() {
		defer close(finished)
		done()
	}()
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("done deadlocked on a clock that reads the node it closes")
	}

	got, ok := n.endedAt()
	if !ok || !got.Equal(at) {
		t.Errorf("endedAt = %v, %v, want %v, true", got, ok, at)
	}
}

func TestIDIs32HexDigitsAndUnique(t *testing.T) {
	t.Parallel()
	hex := regexp.MustCompile(`^[0-9a-f]{32}$`)
	seen := make(map[string]bool)
	for range 1000 {
		ctx, done := Entry(t.Context())
		id := ID(ctx)
		done()
		if !hex.MatchString(id) {
			t.Fatalf("ID = %q, want 32 lowercase hex digits", id)
		}
		if seen[id] {
			t.Fatalf("ID %q repeated", id)
		}
		seen[id] = true
	}
}

func TestBareContextHoldsNoNode(t *testing.T) {
	t.Parallel()
	if got := ID(t.Context()); got != "" {
		t.Errorf("ID = %q, want empty", got)
	}
	if n := nodeFrom(t.Context()); n != nil {
		t.Errorf("nodeFrom = %v, want nil", n)
	}
}

func TestEntryOnBareContextIsRoot(t *testing.T) {
	t.Parallel()
	ctx, done := Entry(t.Context())
	defer done()
	n := nodeFrom(ctx)
	if n == nil {
		t.Fatal("Entry returned a context with no node")
	}
	if n.parent != nil {
		t.Errorf("parent = %v, want nil", n.parent)
	}
	if n.remote {
		t.Error("remote = true, want false")
	}
}

func TestEntryIsChildOfContextNode(t *testing.T) {
	t.Parallel()
	parentCtx, parentDone := Entry(t.Context())
	defer parentDone()
	ctx, done := Entry(parentCtx)
	defer done()

	if got, want := nodeFrom(ctx).parent, nodeFrom(parentCtx); got != want {
		t.Errorf("parent = %p, want %p", got, want)
	}
	if ID(ctx) == ID(parentCtx) {
		t.Error("child has its parent's ID")
	}
}

func TestIsolatedIsRootKeepingCancellationDeadlineAndValues(t *testing.T) {
	t.Parallel()
	type valueKey struct{}
	deadline := time.Now().Add(time.Hour)
	base, cancel := context.WithDeadline(context.WithValue(t.Context(), valueKey{}, "v"), deadline)
	base, baseDone := Entry(base)
	defer baseDone()

	ctx, done := Isolated(base)
	defer done()

	if n := nodeFrom(ctx); n == nil || n.parent != nil {
		t.Fatalf("Isolated node = %v, want a root", n)
	}
	if ID(ctx) == ID(base) {
		t.Error("Isolated kept the node of ctx")
	}
	if got, ok := ctx.Deadline(); !ok || !got.Equal(deadline) {
		t.Errorf("Deadline = %v, %v, want %v, true", got, ok, deadline)
	}
	if got := ctx.Value(valueKey{}); got != "v" {
		t.Errorf("Value = %v, want v", got)
	}
	cancel()
	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Errorf("Err after cancel = %v, want context.Canceled", ctx.Err())
	}
}

func TestDoneRecordsEndTimeOnceFromClock(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	c := clocktest.New(start)
	ctx, done := Entry(t.Context(), WithClock(c))
	n := nodeFrom(ctx)

	if !n.started.Equal(start) {
		t.Errorf("started = %v, want %v", n.started, start)
	}
	if _, ok := n.endedAt(); ok {
		t.Fatal("node closed before done")
	}

	c.Advance(time.Minute)
	done()
	c.Advance(time.Minute)
	done()

	got, ok := n.endedAt()
	if !ok || !got.Equal(start.Add(time.Minute)) {
		t.Errorf("endedAt = %v, %v, want %v, true", got, ok, start.Add(time.Minute))
	}
}

func TestDoneOnClosedNodeDoesNotReadClock(t *testing.T) {
	t.Parallel()
	c := &countingClock{Clock: clocktest.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))}
	_, done := Entry(t.Context(), WithClock(c))
	before := c.reads.Load()

	done()
	if got := c.reads.Load() - before; got != 1 {
		t.Errorf("first done read the clock %d times, want 1", got)
	}
	done()
	if got := c.reads.Load() - before; got != 1 {
		t.Errorf("second done read the clock %d times in total, want 1", got)
	}
}

func TestChildInheritsClockUnlessGivenOne(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	c := clocktest.New(start)
	root, rootDone := Isolated(t.Context(), WithClock(c))
	defer rootDone()

	child, childDone := Entry(root)
	defer childDone()
	if got := nodeFrom(child).started; !got.Equal(start) {
		t.Errorf("child started = %v, want the inherited clock's %v", got, start)
	}

	other := clocktest.New(start.Add(time.Hour))
	own, ownDone := Entry(root, WithClock(other))
	defer ownDone()
	if got := nodeFrom(own).started; !got.Equal(start.Add(time.Hour)) {
		t.Errorf("started = %v, want the given clock's %v", got, start.Add(time.Hour))
	}
}

func TestDoneDropsLaterStore(t *testing.T) {
	t.Parallel()
	ctx, done := Entry(t.Context())
	n := nodeFrom(ctx)
	k := propKey{name: "k", typ: reflect.TypeFor[string]()}

	if !n.store(k, "before") {
		t.Fatal("store on an open node was dropped")
	}
	done()
	if !n.isClosed() {
		t.Fatal("isClosed = false after done")
	}
	if n.store(k, "after") {
		t.Error("store on a closed node was kept")
	}
	if v, _ := n.lookup(k); v != "before" {
		t.Errorf("lookup = %v, want before", v)
	}
}

func TestLookupWalksToNearestAncestor(t *testing.T) {
	t.Parallel()
	rootCtx, rootDone := Entry(t.Context())
	defer rootDone()
	midCtx, midDone := Entry(rootCtx)
	defer midDone()
	leafCtx, leafDone := Entry(midCtx)
	defer leafDone()

	k := propKey{name: "k", typ: reflect.TypeFor[string]()}
	sameNameOtherType := propKey{name: "k", typ: reflect.TypeFor[int]()}
	nodeFrom(rootCtx).store(k, "root")
	if v, ok := nodeFrom(leafCtx).lookup(k); !ok || v != "root" {
		t.Errorf("lookup = %v, %v, want root, true", v, ok)
	}
	nodeFrom(midCtx).store(k, "mid")
	if v, _ := nodeFrom(leafCtx).lookup(k); v != "mid" {
		t.Errorf("lookup = %v, want mid", v)
	}
	if _, ok := nodeFrom(leafCtx).lookup(sameNameOtherType); ok {
		t.Error("lookup found a key of another type")
	}
	nodeFrom(leafCtx).store(k, "leaf")
	if v, _ := nodeFrom(rootCtx).lookup(k); v != "root" {
		t.Errorf("root lookup = %v, want root", v)
	}
}

var errFn = errors.New("fn failed")

func TestExecuteRunsUnderChildAndCloses(t *testing.T) {
	t.Parallel()
	parent, parentDone := Entry(t.Context())
	defer parentDone()

	var n *node
	err := Execute(parent, func(ctx context.Context) error {
		n = nodeFrom(ctx)
		if n.isClosed() {
			t.Error("node closed while fn runs")
		}
		return errFn
	})
	if !errors.Is(err, errFn) {
		t.Errorf("Execute = %v, want %v", err, errFn)
	}
	if n.parent != nodeFrom(parent) {
		t.Error("Execute's node is not a child of ctx's node")
	}
	if !n.isClosed() {
		t.Error("node open after Execute")
	}
}

func TestExecuteIsolatedRunsUnderRootAndCloses(t *testing.T) {
	t.Parallel()
	parent, parentDone := Entry(t.Context())
	defer parentDone()

	var n *node
	if err := ExecuteIsolated(parent, func(ctx context.Context) error {
		n = nodeFrom(ctx)
		return nil
	}); err != nil {
		t.Fatalf("ExecuteIsolated = %v", err)
	}
	if n.parent != nil {
		t.Error("ExecuteIsolated's node has a parent")
	}
	if !n.isClosed() {
		t.Error("node open after ExecuteIsolated")
	}
}

func TestExecuteClosesOnPanic(t *testing.T) {
	t.Parallel()
	for name, execute := range map[string]func(context.Context, func(context.Context) error, ...Option) error{
		"Execute":         Execute,
		"ExecuteIsolated": ExecuteIsolated,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var n *node
			func() {
				defer func() {
					if recover() == nil {
						t.Error("panic did not propagate")
					}
				}()
				_ = execute(t.Context(), func(ctx context.Context) error {
					n = nodeFrom(ctx)
					panic("boom")
				})
			}()
			if !n.isClosed() {
				t.Error("node open after a panic in fn")
			}
		})
	}
}

func TestEntryRemoteBuildsRootRemoteRequest(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	c := clocktest.New(start)
	root, rootDone := Isolated(t.Context(), WithClock(c))
	defer rootDone()
	c.Advance(time.Minute)

	ctx, done := EntryRemote(root, "caller-id.1_A")
	n := nodeFrom(ctx)
	remote := n.parent
	if remote == nil || !remote.remote {
		t.Fatalf("parent = %v, want a Remote parent", remote)
	}
	if remote.id != "caller-id.1_A" {
		t.Errorf("Remote parent ID = %q, want caller-id.1_A", remote.id)
	}
	if remote.parent != nodeFrom(root) {
		t.Error("Remote parent is not a child of ctx's node")
	}
	if !remote.started.IsZero() {
		t.Errorf("Remote parent started = %v, want the zero time", remote.started)
	}
	if !n.started.Equal(start.Add(time.Minute)) {
		t.Errorf("request node started = %v, want %v", n.started, start.Add(time.Minute))
	}
	if !nodeFrom(root).started.Equal(start) {
		t.Errorf("root started = %v, want %v", nodeFrom(root).started, start)
	}
	if n.remote {
		t.Error("request node is marked remote")
	}
	if ID(ctx) == "caller-id.1_A" {
		t.Error("request node took the received ID")
	}

	done()
	if !n.isClosed() || !remote.isClosed() {
		t.Errorf("closed: request %v, remote %v, want both", n.isClosed(), remote.isClosed())
	}
	if nodeFrom(root).isClosed() {
		t.Error("done closed the root")
	}
}

func TestEntryRemoteOnBareContext(t *testing.T) {
	t.Parallel()
	ctx, done := EntryRemote(t.Context(), "abc")
	defer done()
	remote := nodeFrom(ctx).parent
	if remote == nil || !remote.remote || remote.parent != nil {
		t.Fatalf("parent = %v, want a Remote parent with no parent", remote)
	}
}

func TestEntryRemoteIgnoresInvalidID(t *testing.T) {
	t.Parallel()
	root, rootDone := Isolated(t.Context())
	defer rootDone()

	for _, id := range []string{"", "has space", strings.Repeat("a", 129)} {
		ctx, done := EntryRemote(root, id)
		n := nodeFrom(ctx)
		if n.parent != nodeFrom(root) {
			t.Errorf("EntryRemote(%q): parent is not ctx's node", id)
		}
		done()
		if !n.isClosed() {
			t.Errorf("EntryRemote(%q): node open after done", id)
		}
	}
}

func TestValidID(t *testing.T) {
	t.Parallel()
	tests := []struct {
		id   string
		want bool
	}{
		{"", false},
		{"a", true},
		{"0123456789abcdef0123456789abcdef", true},
		{"AZaz09._-", true},
		{strings.Repeat("x", 128), true},
		{strings.Repeat("x", 129), false},
		{"a b", false},
		{"a/b", false},
		{"a:b", false},
		{"é", false},
		{"a\n", false},
	}
	for _, tt := range tests {
		if got := ValidID(tt.id); got != tt.want {
			t.Errorf("ValidID(%q) = %v, want %v", tt.id, got, tt.want)
		}
	}
}

func TestEntryPointNamesCaller(t *testing.T) {
	t.Parallel()
	const fn = "go.vipengele.org/commons/execctx.TestEntryPointNamesCaller"
	check := func(t *testing.T, name string, e entryPoint) {
		t.Helper()
		if !strings.HasPrefix(e.function, fn) {
			t.Errorf("%s: function = %q, want %s", name, e.function, fn)
		}
		if e.file != "execctx_test.go" || e.line == 0 {
			t.Errorf("%s: file:line = %s:%d, want execctx_test.go", name, e.file, e.line)
		}
		want := e.function + " " + e.file + ":" + strconv.Itoa(e.line)
		if got := e.format(); got != want {
			t.Errorf("%s: format = %q, want %q", name, got, want)
		}
	}

	ctx, done := Entry(t.Context())
	done()
	check(t, "Entry", nodeFrom(ctx).entry)

	ctx, done = Isolated(t.Context())
	done()
	check(t, "Isolated", nodeFrom(ctx).entry)

	ctx, done = EntryRemote(t.Context(), "abc")
	done()
	check(t, "EntryRemote", nodeFrom(ctx).entry)
	if got := nodeFrom(ctx).parent.entry; got != (entryPoint{}) {
		t.Errorf("Remote parent entry point = %v, want empty", got)
	}

	ctx, done = EntryRemote(t.Context(), "")
	done()
	check(t, "EntryRemote invalid", nodeFrom(ctx).entry)

	var e entryPoint
	_ = Execute(t.Context(), func(ctx context.Context) error {
		e = nodeFrom(ctx).entry
		return nil
	})
	check(t, "Execute", e)

	_ = ExecuteIsolated(t.Context(), func(ctx context.Context) error {
		e = nodeFrom(ctx).entry
		return nil
	})
	check(t, "ExecuteIsolated", e)

	if got := (entryPoint{}).format(); got != "" {
		t.Errorf("zero format = %q, want empty", got)
	}
}

func TestDoneRacesStoreAndLookup(t *testing.T) {
	t.Parallel()
	rootCtx, rootDone := Entry(t.Context())
	midCtx, midDone := Entry(rootCtx)
	leafCtx, leafDone := Entry(midCtx)
	k := propKey{name: "k", typ: reflect.TypeFor[int]()}

	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			for j := range 200 {
				nodeFrom(midCtx).store(k, i*1000+j)
				nodeFrom(leafCtx).lookup(k)
				nodeFrom(rootCtx).store(k, j)
			}
		})
	}
	wg.Go(midDone)
	wg.Go(rootDone)
	wg.Go(leafDone)
	wg.Go(midDone)
	wg.Wait()

	for _, ctx := range []context.Context{rootCtx, midCtx, leafCtx} {
		if !nodeFrom(ctx).isClosed() {
			t.Errorf("node %s open after done", ID(ctx))
		}
	}
}

func TestServiceNameReadByDescendants(t *testing.T) {
	t.Parallel()
	root, rootDone := Isolated(t.Context(), WithServiceName("billing"))
	defer rootDone()
	child, childDone := Entry(root)
	defer childDone()
	remote, remoteDone := EntryRemote(child, "abc")
	defer remoteDone()

	for name, ctx := range map[string]context.Context{"root": root, "child": child, "remote": remote} {
		if got := ServiceName(ctx); got != "billing" {
			t.Errorf("ServiceName(%s) = %q, want billing", name, got)
		}
	}
	if got := nodeFrom(remote).parent.name; got != "billing" {
		t.Errorf("Remote parent name = %q, want billing", got)
	}
}

func TestIsolatedWithoutNameKeepsContextNodeName(t *testing.T) {
	t.Parallel()
	root, rootDone := Isolated(t.Context(), WithServiceName("billing"))
	defer rootDone()
	isolated, done := Isolated(root)
	defer done()
	if got := ServiceName(isolated); got != "billing" {
		t.Errorf("ServiceName = %q, want billing", got)
	}
	renamed, renamedDone := Isolated(root, WithServiceName("audit"))
	defer renamedDone()
	if got := ServiceName(renamed); got != "audit" {
		t.Errorf("ServiceName = %q, want audit", got)
	}
}

func TestInvalidServiceNameReadsAbsent(t *testing.T) {
	t.Parallel()
	if got := ServiceName(t.Context()); got != "" {
		t.Errorf("ServiceName(bare) = %q, want empty", got)
	}
	for _, name := range []string{"", "has space", strings.Repeat("a", 65)} {
		ctx, done := Isolated(t.Context(), WithServiceName(name))
		if got := ServiceName(ctx); got != "" {
			t.Errorf("WithServiceName(%q): ServiceName = %q, want empty", name, got)
		}
		done()
	}
}

func TestEntryAndEntryRemoteIgnoreServiceName(t *testing.T) {
	t.Parallel()
	root, rootDone := Isolated(t.Context(), WithServiceName("billing"))
	defer rootDone()

	entry, entryDone := Entry(root, WithServiceName("other"))
	defer entryDone()
	remote, remoteDone := EntryRemote(root, "abc", WithServiceName("other"))
	defer remoteDone()
	invalid, invalidDone := EntryRemote(root, "", WithServiceName("other"))
	defer invalidDone()
	if err := Execute(root, func(ctx context.Context) error {
		if got := ServiceName(ctx); got != "billing" {
			t.Errorf("Execute: ServiceName = %q, want billing", got)
		}
		return nil
	}, WithServiceName("other")); err != nil {
		t.Fatal(err)
	}

	for name, ctx := range map[string]context.Context{"Entry": entry, "EntryRemote": remote, "EntryRemote invalid": invalid} {
		if got := ServiceName(ctx); got != "billing" {
			t.Errorf("%s: ServiceName = %q, want billing", name, got)
		}
	}
	bare, bareDone := Entry(t.Context(), WithServiceName("other"))
	defer bareDone()
	if got := ServiceName(bare); got != "" {
		t.Errorf("Entry on bare context: ServiceName = %q, want empty", got)
	}
}

func TestValidServiceName(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		want bool
	}{
		{"", false},
		{"a", true},
		{"AZaz09._-", true},
		{strings.Repeat("x", 64), true},
		{strings.Repeat("x", 65), false},
		{"a b", false},
		{"a/b", false},
		{"é", false},
		{"a\n", false},
	}
	for _, tt := range tests {
		if got := ValidServiceName(tt.name); got != tt.want {
			t.Errorf("ValidServiceName(%q) = %v, want %v", tt.name, got, tt.want)
		}
	}
}
