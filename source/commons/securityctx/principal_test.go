package securityctx_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"go.vipengele.org/commons/securityctx"
)

func TestPrincipalAccessors(t *testing.T) {
	u := securityctx.User("alice")
	if u.Kind() != securityctx.KindUser || u.ID() != "alice" {
		t.Errorf("User(alice) = %q %q", u.Kind(), u.ID())
	}
	s := securityctx.System("billing")
	if s.Kind() != securityctx.KindSystem || s.ID() != "billing" {
		t.Errorf("System(billing) = %q %q", s.Kind(), s.ID())
	}
	if string(securityctx.KindUser) != "user" || string(securityctx.KindSystem) != "system" {
		t.Errorf("kinds = %q %q, want user system", securityctx.KindUser, securityctx.KindSystem)
	}
}

// ofKind is an application's Principal of any Kind.
type ofKind struct {
	*account
	kind securityctx.Kind
}

func (p ofKind) Kind() securityctx.Kind { return p.kind }

func TestPrincipalValidate(t *testing.T) {
	valid := []securityctx.Principal{
		securityctx.User("alice"),
		securityctx.User("alice@example.com"),
		securityctx.User("Zoë Ünïcode"),
		securityctx.User(strings.Repeat("a", 256)),
		securityctx.System("billing"),
		securityctx.System("svc.billing_v2-eu"),
	}
	for _, p := range valid {
		if err := securityctx.Validate(p); err != nil {
			t.Errorf("%q %q: Validate() = %v, want nil", p.Kind(), p.ID(), err)
		}
	}

	invalid := map[string]securityctx.Principal{
		"empty user":             securityctx.User(""),
		"over-long user":         securityctx.User(strings.Repeat("a", 257)),
		"user with newline":      securityctx.User("alice\nbob"),
		"user with NUL":          securityctx.User("alice\x00"),
		"user with C1 control":   securityctx.User("alice\u0085"),
		"user with invalid UTF8": securityctx.User("alice\xff"),
		"empty service":          securityctx.System(""),
		"service with space":     securityctx.System("bill ing"),
		"over-long service":      securityctx.System(strings.Repeat("s", 65)),
		"nil principal":          nil,
		"unknown kind":           ofKind{&account{id: "alice"}, "robot"},
		"empty kind":             ofKind{&account{id: "alice"}, ""},
	}
	for name, p := range invalid {
		t.Run(name, func(t *testing.T) {
			if err := securityctx.Validate(p); !errors.Is(err, securityctx.ErrInvalidPrincipal) {
				t.Errorf("Validate() = %v, want ErrInvalidPrincipal", err)
			}
		})
	}
}

func TestPrincipalIsComparable(t *testing.T) {
	a, b := securityctx.User("a"), securityctx.User("a")
	if a != b {
		t.Error("equal users compare unequal")
	}
	if securityctx.User("a") == securityctx.System("a") {
		t.Error("a user and a system principal with one ID compare equal")
	}
}

func TestNoExportedFields(t *testing.T) {
	for _, typ := range []reflect.Type{
		reflect.TypeOf(securityctx.User("a")),
		reflect.TypeOf(securityctx.ScopeClaim("a")),
		reflect.TypeFor[securityctx.SecurityContext](),
	} {
		for f := range typ.Fields() {
			if f.IsExported() {
				t.Errorf("%s has exported field %s", typ, f.Name)
			}
		}
	}
}

func TestUserAndSystemHaveNoClaims(t *testing.T) {
	for _, p := range []securityctx.Principal{securityctx.User("alice"), securityctx.System("billing")} {
		has, err := p.HasClaim(context.Background(), securityctx.ScopeClaim("jobs:read"))
		if has || err != nil {
			t.Errorf("%v: HasClaim = %v, %v; want false, nil", p, has, err)
		}
	}
}

func TestScopeClaim(t *testing.T) {
	c := securityctx.ScopeClaim("jobs:read")
	if c.Type() != "scope" || c.Value() != "jobs:read" {
		t.Errorf("ScopeClaim = %q %q, want scope jobs:read", c.Type(), c.Value())
	}
}

// account is an application's own Principal, holding scopes.
type account struct {
	id     string
	scopes []string
}

func (*account) Kind() securityctx.Kind { return securityctx.KindUser }

func (a *account) ID() string { return a.id }

func (a *account) HasClaim(_ context.Context, c securityctx.Claim) (bool, error) {
	return c.Type() == "scope" && slices.Contains(a.scopes, c.Value()), nil
}

func TestAnApplicationsPrincipalIsReadBackAndAnswersItsClaims(t *testing.T) {
	want := &account{id: "alice", scopes: []string{"jobs:read"}}
	ctx := establish(t, executing(t), want)

	s, ok := securityctx.From(ctx)
	if !ok || s.Principal() != securityctx.Principal(want) {
		t.Fatalf("Principal() = %v %v, want the value established", s.Principal(), ok)
	}
	has, err := s.Principal().HasClaim(ctx, securityctx.ScopeClaim("jobs:read"))
	if !has || err != nil {
		t.Errorf("HasClaim(jobs:read) = %v, %v; want true, nil", has, err)
	}
	has, err = s.Principal().HasClaim(ctx, securityctx.ScopeClaim("jobs:write"))
	if has || err != nil {
		t.Errorf("HasClaim(jobs:write) = %v, %v; want false, nil", has, err)
	}
}

func TestAnApplicationsPrincipalIsValidated(t *testing.T) {
	_, err := securityctx.Establish(executing(t), &account{id: "alice\nbob"})
	if !errors.Is(err, securityctx.ErrInvalidPrincipal) {
		t.Errorf("Establish = %v, want ErrInvalidPrincipal", err)
	}
}
