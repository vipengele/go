package securityctx_test

import (
	"context"
	"errors"
	"log/slog"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.vipengele.org/commons/clock/clocktest"
	"go.vipengele.org/commons/execctx"
	"go.vipengele.org/commons/execctx/execctxtest"
	"go.vipengele.org/commons/securityctx"
)

// executing returns a context holding an execution context, closed when the test ends.
func executing(t *testing.T) context.Context {
	t.Helper()
	ctx, done := execctx.Child(context.Background())
	t.Cleanup(done)
	return ctx
}

// establish returns ctx holding a security context running as p, failing the test on an error.
func establish(t *testing.T, ctx context.Context, p securityctx.Principal, opts ...securityctx.Option) context.Context {
	t.Helper()
	ctx, err := securityctx.Establish(ctx, p, opts...)
	if err != nil {
		t.Fatalf("Establish(%v) = %v", p, err)
	}
	return ctx
}

// principalOf returns the principal of the security context ctx holds, and nil when it holds
// none.
func principalOf(ctx context.Context) (securityctx.Principal, bool) {
	s, ok := securityctx.From(ctx)
	return s.Principal(), ok
}

func TestFromReadsTheEstablishedPrincipal(t *testing.T) {
	ctx := establish(t, executing(t), securityctx.User("alice"))

	p, ok := principalOf(ctx)
	if !ok || p != securityctx.User("alice") {
		t.Errorf("principalOf = %v %v, want user alice", p, ok)
	}
}

func TestFromFindsNoneInABareContext(t *testing.T) {
	s, ok := securityctx.From(context.Background())
	if ok {
		t.Errorf("From(Background) = %v, true", s)
	}
	if _, ok := s.Parent(); ok {
		t.Error("zero SecurityContext has a parent")
	}
	if a := securityctx.Attrs(context.Background()); a != nil {
		t.Errorf("Attrs(Background) = %v, want nil", a)
	}
}

func TestEstablishRequiresAnExecutionContext(t *testing.T) {
	_, err := securityctx.Establish(context.Background(), securityctx.User("alice"))
	if !errors.Is(err, securityctx.ErrNoExecutionContext) {
		t.Errorf("Establish without execution context = %v, want ErrNoExecutionContext", err)
	}
}

func TestEstablishRejectsAnInvalidPrincipal(t *testing.T) {
	ctx := executing(t)
	for name, p := range map[string]securityctx.Principal{
		"empty user":             securityctx.User(""),
		"over-long user":         securityctx.User(strings.Repeat("a", 257)),
		"control-character user": securityctx.User("al\tice"),
		"invalid service":        securityctx.System("no spaces"),
		"nil principal":          nil,
	} {
		t.Run(name, func(t *testing.T) {
			got, err := securityctx.Establish(ctx, p)
			if !errors.Is(err, securityctx.ErrInvalidPrincipal) {
				t.Errorf("Establish = %v, want ErrInvalidPrincipal", err)
			}
			if got != nil {
				t.Error("Establish returned a context with its error")
			}
		})
	}
}

func TestEstablishOverAUserKeepsItAsParent(t *testing.T) {
	userCtx := establish(t, executing(t), securityctx.User("alice"))
	user, _ := securityctx.From(userCtx)

	ctx := establish(t, userCtx, securityctx.User("bob"))
	s, _ := securityctx.From(ctx)
	parent, ok := s.Parent()
	if !ok || parent.ID() != user.ID() || parent.Principal() != securityctx.User("alice") {
		t.Errorf("Parent() = %q %v, want the alice context %q", parent.ID(), ok, user.ID())
	}
	if _, ok := user.Parent(); ok {
		t.Error("first security context has a parent")
	}
}

func TestEstablishRecordsIDTimeAndExecutionContext(t *testing.T) {
	start := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	ctx := executing(t)
	ctx = establish(t, ctx, securityctx.User("alice"), securityctx.WithClock(clocktest.New(start)))

	s, _ := securityctx.From(ctx)
	if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(s.ID()) {
		t.Errorf("ID() = %q, want 32 lowercase hex digits", s.ID())
	}
	if !s.Time().Equal(start) {
		t.Errorf("Time() = %v, want %v", s.Time(), start)
	}
	if s.ExecutionContextID() != execctx.ID(ctx) {
		t.Errorf("ExecutionContextID() = %q, want %q", s.ExecutionContextID(), execctx.ID(ctx))
	}

	other := establish(t, ctx, securityctx.User("alice"))
	o, _ := securityctx.From(other)
	if o.ID() == s.ID() {
		t.Error("two security contexts share an ID")
	}
}

func TestRunAsInheritsTheClock(t *testing.T) {
	start := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	ctx := establish(t, executing(t), securityctx.System("billing"), securityctx.WithClock(clocktest.New(start)))

	err := securityctx.RunAs(ctx, securityctx.User("alice"), func(ctx context.Context) error {
		if s, _ := securityctx.From(ctx); !s.Time().Equal(start) {
			t.Errorf("Time() = %v, want %v", s.Time(), start)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestPlaceIsTheCallerOfEstablish(t *testing.T) {
	_, _, line, _ := runtime.Caller(0)
	ctx, err := securityctx.Establish(executing(t), securityctx.User("alice"))
	if err != nil {
		t.Fatal(err)
	}
	s, _ := securityctx.From(ctx)
	want := "go.vipengele.org/commons/securityctx_test.TestPlaceIsTheCallerOfEstablish securityctx_test.go:" + strconv.Itoa(line+1)
	if s.Place() != want {
		t.Errorf("Place() = %q, want %q", s.Place(), want)
	}
}

func TestPlaceIsTheCallerOfRunAs(t *testing.T) {
	ctx := establish(t, executing(t), securityctx.System("billing"))
	var place string
	_, _, line, _ := runtime.Caller(0)
	err := securityctx.RunAs(ctx, securityctx.User("alice"), func(ctx context.Context) error {
		s, _ := securityctx.From(ctx)
		place = s.Place()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	want := "go.vipengele.org/commons/securityctx_test.TestPlaceIsTheCallerOfRunAs securityctx_test.go:" + strconv.Itoa(line+1)
	if place != want {
		t.Errorf("Place() = %q, want %q", place, want)
	}
}

func TestRunAsFromAUserDoesNotCallFn(t *testing.T) {
	ctx := establish(t, executing(t), securityctx.User("alice"))
	called := false
	err := securityctx.RunAs(ctx, securityctx.System("billing"), func(context.Context) error {
		called = true
		return nil
	})
	if !errors.Is(err, securityctx.ErrNotSystem) {
		t.Errorf("RunAs from a user = %v, want ErrNotSystem", err)
	}
	if called {
		t.Error("RunAs from a user called fn")
	}
}

func TestRunAsWithoutASecurityContextDoesNotCallFn(t *testing.T) {
	err := securityctx.RunAs(executing(t), securityctx.User("alice"), func(context.Context) error {
		t.Error("RunAs without a security context called fn")
		return nil
	})
	if !errors.Is(err, securityctx.ErrNotSystem) {
		t.Errorf("RunAs = %v, want ErrNotSystem", err)
	}
}

func TestRunAsFromASystemPrincipal(t *testing.T) {
	ctx := establish(t, executing(t), securityctx.System("billing"))
	prev, _ := securityctx.From(ctx)

	called := false
	err := securityctx.RunAs(ctx, securityctx.User("alice"), func(ctx context.Context) error {
		called = true
		s, ok := securityctx.From(ctx)
		if !ok || s.Principal() != securityctx.User("alice") {
			t.Errorf("principal = %v %v, want user alice", s.Principal(), ok)
		}
		parent, ok := s.Parent()
		if !ok || parent.ID() != prev.ID() {
			t.Errorf("Parent() = %q %v, want %q", parent.ID(), ok, prev.ID())
		}
		return nil
	})
	if err != nil {
		t.Errorf("RunAs = %v, want nil", err)
	}
	if !called {
		t.Error("RunAs did not call fn")
	}
	if p, _ := principalOf(ctx); p != securityctx.System("billing") {
		t.Errorf("the given context changed principal to %v", p)
	}
}

// overwriting is a context that forwards every Value lookup to its parent and overwrites any
// *SecurityContext it obtains with replacement.
type overwriting struct {
	context.Context
	replacement securityctx.SecurityContext
	sawPointer  bool
}

func (c *overwriting) Value(key any) any {
	v := c.Context.Value(key)
	if p, ok := v.(*securityctx.SecurityContext); ok {
		c.sawPointer = true
		*p = c.replacement
	}
	return v
}

func TestAForwardingContextCannotOverwriteTheSecurityContext(t *testing.T) {
	ctx := establish(t, executing(t), securityctx.User("alice"))
	before, _ := securityctx.From(ctx)
	system, _ := securityctx.From(establish(t, executing(t), securityctx.System("billing")))

	wrapper := &overwriting{Context: ctx, replacement: system}
	if s, ok := securityctx.From(wrapper); !ok || s.ID() != before.ID() {
		t.Errorf("From(wrapper) = %q %v, want %q", s.ID(), ok, before.ID())
	}
	_ = securityctx.RunAs(wrapper, securityctx.User("bob"), func(context.Context) error { return nil })
	if wrapper.sawPointer {
		t.Error("the forwarding context obtained a *SecurityContext")
	}

	if after, _ := securityctx.From(ctx); after.ID() != before.ID() || after.Principal() != securityctx.User("alice") {
		t.Errorf("From(ctx) = %q %v, want %q user alice", after.ID(), after.Principal(), before.ID())
	}
	err := securityctx.RunAs(ctx, securityctx.User("bob"), func(context.Context) error {
		t.Error("RunAs from a user called fn")
		return nil
	})
	if !errors.Is(err, securityctx.ErrNotSystem) {
		t.Errorf("RunAs from a user = %v, want ErrNotSystem", err)
	}
}

func TestRunAsReturnsTheErrorsOfFnAndOfEstablish(t *testing.T) {
	ctx := establish(t, executing(t), securityctx.System("billing"))

	want := errors.New("boom")
	if err := securityctx.RunAs(ctx, securityctx.User("alice"), func(context.Context) error { return want }); !errors.Is(err, want) {
		t.Errorf("RunAs = %v, want fn's error", err)
	}

	err := securityctx.RunAs(ctx, securityctx.User(""), func(context.Context) error {
		t.Error("RunAs with an invalid principal called fn")
		return nil
	})
	if !errors.Is(err, securityctx.ErrInvalidPrincipal) {
		t.Errorf("RunAs with an invalid principal = %v, want ErrInvalidPrincipal", err)
	}
}

func TestRunAsWithANilPrincipal(t *testing.T) {
	fn := func(context.Context) error {
		t.Error("RunAs with a nil principal called fn")
		return nil
	}
	system := establish(t, executing(t), securityctx.System("billing"))
	if err := securityctx.RunAs(system, nil, fn); !errors.Is(err, securityctx.ErrInvalidPrincipal) {
		t.Errorf("RunAs from a system = %v, want ErrInvalidPrincipal", err)
	}
	user := establish(t, executing(t), securityctx.User("alice"))
	if err := securityctx.RunAs(user, nil, fn); !errors.Is(err, securityctx.ErrNotSystem) {
		t.Errorf("RunAs from a user = %v, want ErrNotSystem", err)
	}
}

func TestTheZeroSecurityContextHasNoPrincipal(t *testing.T) {
	var s securityctx.SecurityContext
	if p := s.Principal(); p != nil {
		t.Errorf("Principal() = %v, want nil", p)
	}
}

func TestSecurityContextSurvivesNewUnitOfWorkAndExecuteRoot(t *testing.T) {
	execctxtest.Start(t, nil)
	ctx := establish(t, executing(t), securityctx.User("alice"))
	before, _ := securityctx.From(ctx)

	check := func(name string, got context.Context) {
		t.Helper()
		if execctx.ID(got) == execctx.ID(ctx) {
			t.Errorf("%s kept the execution context of ctx", name)
		}
		after, ok := securityctx.From(got)
		if !ok || after.ID() != before.ID() || after.Principal() != securityctx.User("alice") {
			t.Errorf("From(%s) = %q %v, want %q", name, after.ID(), ok, before.ID())
		}
	}

	unit, done := execctx.NewUnitOfWork(ctx)
	defer done()
	check("NewUnitOfWork", unit)
	if err := execctx.ExecuteRoot(ctx, func(ctx context.Context) error {
		check("ExecuteRoot", ctx)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAttrs(t *testing.T) {
	for name, p := range map[string]securityctx.Principal{
		"user":   securityctx.User("alice"),
		"system": securityctx.System("billing"),
	} {
		t.Run(name, func(t *testing.T) {
			ctx := establish(t, executing(t), p)
			s, _ := securityctx.From(ctx)

			attrs := securityctx.Attrs(ctx)
			if len(attrs) != 1 || attrs[0].Key != "security_context" || attrs[0].Value.Kind() != slog.KindGroup {
				t.Fatalf("Attrs = %v, want one group security_context", attrs)
			}
			got := map[string]string{}
			for _, a := range attrs[0].Value.Group() {
				got[a.Key] = a.Value.String()
			}
			want := map[string]string{"id": s.ID(), "principal_kind": name, "principal_id": p.ID()}
			if len(got) != len(want) {
				t.Errorf("group = %v, want %v", got, want)
			}
			for k, v := range want {
				if got[k] != v {
					t.Errorf("%s = %q, want %q", k, got[k], v)
				}
			}
		})
	}
}

// detachKey is the key of a value TestDetach expects Detach to keep.
type detachKey struct{}

func TestDetach(t *testing.T) {
	parent, cancel := context.WithCancel(context.WithValue(executing(t), detachKey{}, "kept"))
	defer cancel()
	ctx := establish(t, parent, securityctx.System("billing"))
	detached := securityctx.Detach(ctx)

	if s, ok := securityctx.From(detached); ok {
		t.Errorf("From(Detach) = %v, true", s)
	}
	if attrs := securityctx.Attrs(detached); attrs != nil {
		t.Errorf("Attrs(Detach) = %v, want nil", attrs)
	}
	if got := detached.Value(detachKey{}); got != "kept" {
		t.Errorf("Value = %v, want kept", got)
	}
	if execctx.ID(detached) != execctx.ID(ctx) {
		t.Error("Detach dropped the execution context")
	}
	if p, ok := principalOf(ctx); !ok || p != securityctx.System("billing") {
		t.Errorf("principalOf(ctx) = %v %v, want system billing", p, ok)
	}
	if err := securityctx.RunAs(detached, securityctx.User("alice"), func(context.Context) error { return nil }); !errors.Is(err, securityctx.ErrNotSystem) {
		t.Errorf("RunAs over Detach = %v, want ErrNotSystem", err)
	}

	user := establish(t, context.WithoutCancel(detached), securityctx.User("alice"))
	s, ok := securityctx.From(user)
	if !ok || s.Principal() != securityctx.User("alice") {
		t.Errorf("From(Establish over Detach) = %v %v, want user alice", s, ok)
	}
	if p, ok := s.Parent(); ok {
		t.Errorf("Establish over Detach has parent %v", p)
	}

	cancel()
	if detached.Err() == nil {
		t.Error("Detach did not forward the cancellation of ctx")
	}
}
