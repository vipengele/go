package securityctx_test

import (
	"errors"
	"reflect"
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
		if err := p.Validate(); err != nil {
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
		"zero principal":         {},
	}
	for name, p := range invalid {
		t.Run(name, func(t *testing.T) {
			if err := p.Validate(); !errors.Is(err, securityctx.ErrInvalidPrincipal) {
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
		reflect.TypeFor[securityctx.Principal](),
		reflect.TypeFor[securityctx.SecurityContext](),
	} {
		for f := range typ.Fields() {
			if f.IsExported() {
				t.Errorf("%s has exported field %s", typ, f.Name)
			}
		}
	}
}
