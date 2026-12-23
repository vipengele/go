package execctx

import (
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.vipengele.org/commons/clock"
	"go.vipengele.org/commons/clock/clocktest"
)

func TestGetReturnsNearestValue(t *testing.T) {
	t.Parallel()
	tenant := NewKey[string]("tenant")
	root, rootDone := Child(t.Context())
	defer rootDone()
	mid, midDone := Child(root)
	defer midDone()
	leaf, leafDone := Child(mid)
	defer leafDone()

	tenant.Set(root, "root")
	tenant.Set(mid, "mid")
	if got, ok := tenant.Get(leaf); !ok || got != "mid" {
		t.Errorf("Get = %q, %v, want mid, true", got, ok)
	}
	if got, ok := tenant.Get(root); !ok || got != "root" {
		t.Errorf("root Get = %q, %v, want root, true", got, ok)
	}
}

func TestAncestorNeverSeesDescendantValue(t *testing.T) {
	t.Parallel()
	tenant := NewKey[string]("tenant")
	parent, parentDone := Child(t.Context())
	defer parentDone()
	child, childDone := Child(parent)
	defer childDone()

	tenant.Set(child, "child")
	if got, ok := tenant.Get(parent); ok {
		t.Errorf("parent Get = %q, true, want absent", got)
	}
}

func TestGetSeesLaterAncestorSet(t *testing.T) {
	t.Parallel()
	tenant := NewKey[string]("tenant")
	parent, parentDone := Child(t.Context())
	defer parentDone()
	child, childDone := Child(parent)
	defer childDone()

	if _, ok := tenant.Get(child); ok {
		t.Fatal("Get found a value before any Set")
	}
	tenant.Set(parent, "late")
	if got, ok := tenant.Get(child); !ok || got != "late" {
		t.Errorf("Get = %q, %v, want late, true", got, ok)
	}
}

func TestSetReplacesValue(t *testing.T) {
	t.Parallel()
	n := NewKey[int]("n")
	ctx, done := Child(t.Context())
	defer done()

	n.Set(ctx, 1)
	n.Set(ctx, 2)
	if got, _ := n.Get(ctx); got != 2 {
		t.Errorf("Get = %d, want 2", got)
	}
}

func TestKeysWithSameNameAndTypeShareValue(t *testing.T) {
	t.Parallel()
	ctx, done := Child(t.Context())
	defer done()

	NewKey[string]("k").Set(ctx, "v")
	if got, ok := NewKey[string]("k").Get(ctx); !ok || got != "v" {
		t.Errorf("Get through a second key = %q, %v, want v, true", got, ok)
	}
}

func TestKeysWithSameNameAndOtherTypeAreSeparate(t *testing.T) {
	t.Parallel()
	asString := NewKey[string]("k")
	asInt := NewKey[int]("k")
	ctx, done := Child(t.Context())
	defer done()

	asString.Set(ctx, "v")
	if got, ok := asInt.Get(ctx); ok {
		t.Errorf("int Get = %d, true, want absent", got)
	}
	asInt.Set(ctx, 7)
	if got, _ := asString.Get(ctx); got != "v" {
		t.Errorf("string Get = %q, want v", got)
	}
	if got, _ := asInt.Get(ctx); got != 7 {
		t.Errorf("int Get = %d, want 7", got)
	}
}

func TestKeyOnContextWithoutNode(t *testing.T) {
	t.Parallel()
	k := NewKey[string]("k")
	k.Set(t.Context(), "v")
	if got, ok := k.Get(t.Context()); ok || got != "" {
		t.Errorf("Get = %q, %v, want empty, false", got, ok)
	}
}

func TestZeroKeyIsInert(t *testing.T) {
	t.Parallel()
	var zero Key[string]
	other := NewKey[string]("other")
	ctx, done := Child(t.Context())
	defer done()

	zero.Set(ctx, "v")
	other.Set(ctx, "o")
	if got, ok := zero.Get(ctx); ok || got != "" {
		t.Errorf("Get = %q, %v, want empty, false", got, ok)
	}
	for _, a := range Attrs(ctx) {
		if a.Key == "" {
			t.Errorf("Attrs carries an empty-named attribute: %v", a)
		}
	}
}

func TestSetAfterDoneIsDropped(t *testing.T) {
	t.Parallel()
	k := NewKey[string]("k")
	ctx, done := Child(t.Context())
	k.Set(ctx, "before")
	done()
	k.Set(ctx, "after")
	if got, _ := k.Get(ctx); got != "before" {
		t.Errorf("Get = %q, want before", got)
	}
}

func TestGetOfNilInterfaceValue(t *testing.T) {
	t.Parallel()
	k := NewKey[error]("err")
	ctx, done := Child(t.Context())
	defer done()

	k.Set(ctx, nil)
	if got, ok := k.Get(ctx); !ok || got != nil {
		t.Errorf("Get = %v, %v, want nil, true", got, ok)
	}
	errSet := errors.New("set")
	k.Set(ctx, errSet)
	if got, _ := k.Get(ctx); !errors.Is(got, errSet) {
		t.Errorf("Get = %v, want %v", got, errSet)
	}
}

// checkAttrs reports an error unless attrs holds "n" with value i and "s" with value "v", each
// exactly once.
func checkAttrs(t *testing.T, attrs []slog.Attr, i int) {
	t.Helper()
	var nCount, sCount int
	var n, s any
	for _, a := range attrs {
		switch a.Key {
		case "n":
			nCount++
			n = a.Value.Any()
		case "s":
			sCount++
			s = a.Value.Any()
		}
	}
	if nCount != 1 || sCount != 1 || n != int64(i) || s != "v" {
		t.Errorf("Attrs n = %v (x%d), s = %v (x%d), want %d, \"v\" once each", n, nCount, s, sCount, i)
	}
}

// checkN reports an error unless attrs holds exactly one attribute keyed "n", with value 7.
func checkN(t *testing.T, attrs []slog.Attr) {
	t.Helper()
	var nCount int
	var n any
	for _, a := range attrs {
		if a.Key == "n" {
			nCount++
			n = a.Value.Any()
		}
	}
	if nCount != 1 || n != int64(7) {
		t.Errorf("Attrs n = %v (x%d), want 7 once", n, nCount)
	}
}

// pausingClock is a clock whose Now, once armed, signals entered and then blocks until release
// is closed, so a test holds a closer at its clock read while other goroutines run.
type pausingClock struct {
	clock.Clock
	armed   atomic.Bool
	entered chan struct{}
	release chan struct{}
}

func (c *pausingClock) Now() time.Time {
	if c.armed.CompareAndSwap(true, false) {
		close(c.entered)
		<-c.release
	}
	return c.Clock.Now()
}

func TestConcurrentAttrsAndDoneOnSameNode(t *testing.T) {
	t.Parallel()
	k := NewKey[int]("n")
	c := &pausingClock{
		Clock:   clocktest.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)),
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
	var releaseOnce sync.Once
	releaseClock := func() { releaseOnce.Do(func() { close(c.release) }) }
	t.Cleanup(releaseClock)
	root, rootDone := Child(t.Context())
	defer rootDone()
	ctx, done := Child(root, WithClock(c))
	k.Set(ctx, 7)
	c.armed.Store(true)

	finished := make(chan struct{})
	go func() {
		defer close(finished)
		done()
	}()
	select {
	case <-c.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("done never reached its clock read")
	}

	// done is held at its clock read, before it takes the node's lock, while every reader runs.
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 100 {
				checkN(t, Attrs(ctx))
			}
		})
	}
	readersDone := make(chan struct{})
	go func() {
		wg.Wait()
		close(readersDone)
	}()
	select {
	case <-readersDone:
	case <-time.After(10 * time.Second):
		t.Fatal("readers did not finish while done was held")
	}
	releaseClock()
	select {
	case <-finished:
	case <-time.After(10 * time.Second):
		t.Fatal("done did not finish after release")
	}

	k.Set(ctx, 8)
	if got, ok := k.Get(ctx); !ok || got != 7 {
		t.Errorf("Get after done = %d, %v, want 7, true", got, ok)
	}
	if !nodeFrom(ctx).isClosed() {
		t.Error("node open after done")
	}
	checkN(t, Attrs(ctx))
}

func TestConcurrentAttrsAndDoneRaceOnSameNode(t *testing.T) {
	t.Parallel()
	k := NewKey[int]("n")
	root, rootDone := Child(t.Context())
	defer rootDone()
	ctx, done := Child(root)
	k.Set(ctx, 7)

	// Nothing gates the goroutines, so under -race Attrs reads the node while done's locked
	// write closes it.
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 1000 {
				checkN(t, Attrs(ctx))
			}
		})
	}
	wg.Go(done)
	wg.Wait()

	k.Set(ctx, 8)
	if got, ok := k.Get(ctx); !ok || got != 7 {
		t.Errorf("Get after done = %d, %v, want 7, true", got, ok)
	}
	if !nodeFrom(ctx).isClosed() {
		t.Error("node open after done")
	}
	checkN(t, Attrs(ctx))
}

func TestConcurrentSetGetDoneAttrs(t *testing.T) {
	t.Parallel()
	k := NewKey[int]("n")
	other := NewKey[string]("s")
	root, rootDone := Child(t.Context())
	defer rootDone()

	// Each worker's node holds only its own i, and a Set after done is dropped, so the node
	// keeps the values stored before done.
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Go(func() {
			ctx, done := Child(root)
			for j := range 100 {
				k.Set(root, j)
				k.Set(ctx, i)
				other.Set(ctx, "v")
				if got, ok := k.Get(ctx); !ok || got != i {
					t.Errorf("Get = %d, %v, want %d, true", got, ok, i)
				}
				if got, ok := other.Get(ctx); !ok || got != "v" {
					t.Errorf("child-only Get = %q, %v, want \"v\", true", got, ok)
				}
				checkAttrs(t, Attrs(ctx), i)
				_ = Attrs(root)
				if j == 50 {
					done()
					checkAttrs(t, Attrs(ctx), i)
				}
			}
			done()
			checkAttrs(t, Attrs(ctx), i)
		})
	}
	wg.Wait()
	if _, ok := k.Get(root); !ok {
		t.Error("root lost its value")
	}
	if got, ok := other.Get(root); ok {
		t.Errorf("child-only property leaked to root: %q", got)
	}
	for _, a := range Attrs(root) {
		if a.Key == "s" {
			t.Errorf("root Attrs holds the child-only property: %v", a)
		}
	}
}

func TestNewKeyPanicsOnReservedName(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"", "execution_context", "execution_context.id", "time", "level", "msg", "source", "EXECUTION_CONTEXT", "Msg", "Execution_Context.id", "security_context", "security_context.id", "Security_Context", "SECURITY_CONTEXT.id", "ſecurity_context", "ſecurity_context.id", "correlation_id", "Correlation_ID"} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("NewKey(%q) did not panic", name)
				}
			}()
			NewKey[string](name)
		}()
	}
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("NewKey(\"tenant\") panicked: %v", r)
		}
	}()
	NewKey[string]("tenant")
	NewKey[string]("security_contextual")
	NewKey[string]("execution_contextX")
}
