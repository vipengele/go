package core

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.vipengele.org/commons/securityctx"
)

func TestBearerAuthenticator(t *testing.T) {
	ctx := t.Context()
	a, err := NewBearerAuthenticator("s3cret", securityctx.System("jobs"))
	if err != nil {
		t.Fatal(err)
	}

	r := httptest.NewRequest(http.MethodGet, "/jobs", nil)
	if err := a.Sign(ctx, r); err != nil {
		t.Fatal(err)
	}
	if got := r.Header.Get("Authorization"); got != "Bearer s3cret" {
		t.Errorf("Authorization = %q", got)
	}
	p, err := a.Verify(ctx, r)
	if err != nil || p != securityctx.System("jobs") {
		t.Errorf("Verify of a signed request = %+v, %v", p, err)
	}

	r.Header.Set("Authorization", "bearer s3cret")
	if _, err := a.Verify(ctx, r); err != nil {
		t.Errorf("Verify with a lower-case scheme: %v", err)
	}

	r.Header.Set("Authorization", "Bearer  s3cret")
	if _, err := a.Verify(ctx, r); err != nil {
		t.Errorf("Verify with two spaces before the token: %v", err)
	}

	for name, header := range map[string]string{
		"missing":      "",
		"wrong token":  "Bearer other",
		"prefix":       "Bearer s3cre",
		"wrong scheme": "Basic s3cret",
		"no token":     "Bearer",
		"only spaces":  "Bearer   ",
	} {
		t.Run(name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/jobs", nil)
			if header != "" {
				r.Header.Set("Authorization", header)
			}
			if _, err := a.Verify(ctx, r); !errors.Is(err, ErrUnauthenticated) {
				t.Errorf("Verify(%q) = %v, want ErrUnauthenticated", header, err)
			}
		})
	}
}

func TestBearerAuthenticatorRefusesEmptyToken(t *testing.T) {
	if a, err := NewBearerAuthenticator("", securityctx.System("jobs")); !errors.Is(err, ErrInvalid) || a != nil {
		t.Errorf("NewBearerAuthenticator(\"\") = %v, %v; want nil, ErrInvalid", a, err)
	}
}

func TestBearerAuthenticatorRefusesTokenWithLeadingSpace(t *testing.T) {
	if a, err := NewBearerAuthenticator(" s3cret", securityctx.System("jobs")); !errors.Is(err, ErrInvalid) || a != nil {
		t.Errorf("NewBearerAuthenticator(leading space) = %v, %v; want nil, ErrInvalid", a, err)
	}
}

func TestBearerAuthenticatorRefusesTokenWithTrailingWhitespaceOrControlByte(t *testing.T) {
	const (
		trailing = "invalid: bearer token ends in a space or tab"
		control  = "invalid: bearer token contains a control character"
	)
	for _, tc := range []struct{ token, want string }{
		{"s3cret ", trailing},
		{"s3cret\t", trailing},
		{"s3cret\n", control},
		{"s3c\nret", control},
		{"s3c\x00ret", control},
		{"s3c\x1fret", control},
		{"s3c\x7fret", control},
	} {
		a, err := NewBearerAuthenticator(tc.token, securityctx.System("jobs"))
		if !errors.Is(err, ErrInvalid) || a != nil {
			t.Errorf("NewBearerAuthenticator(%q) = %v, %v; want nil, ErrInvalid", tc.token, a, err)
			continue
		}
		if err.Error() != tc.want {
			t.Errorf("NewBearerAuthenticator(%q) error = %q, want %q", tc.token, err.Error(), tc.want)
		}
	}
}

func TestBearerAuthenticatorAcceptsInteriorSpace(t *testing.T) {
	want := securityctx.System("jobs")
	a, err := NewBearerAuthenticator("s3c ret", want)
	if err != nil || a == nil {
		t.Fatalf("NewBearerAuthenticator = %v, %v; want an authenticator and nil", a, err)
	}
	r := httptest.NewRequest(http.MethodGet, "/jobs", nil)
	if err := a.Sign(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	p, err := a.Verify(t.Context(), r)
	if err != nil || p != want {
		t.Errorf("Verify of the signed request = %+v, %v; want %+v", p, err, want)
	}
}

func TestBearerAuthenticatorAcceptsInteriorTab(t *testing.T) {
	want := securityctx.System("jobs")
	a, err := NewBearerAuthenticator("s3c\tret", want)
	if err != nil || a == nil {
		t.Fatalf("NewBearerAuthenticator = %v, %v; want an authenticator and nil", a, err)
	}
	signed := httptest.NewRequest(http.MethodGet, "/jobs", nil)
	if err := a.Sign(t.Context(), signed); err != nil {
		t.Fatal(err)
	}
	if got := signed.Header.Get("Authorization"); got != "Bearer s3c\tret" {
		t.Fatalf("Authorization = %q, want %q", got, "Bearer s3c\tret")
	}

	r := httptest.NewRequest(http.MethodGet, "/jobs", nil)
	r.Header.Set("Authorization", "Bearer s3c\tret")
	p, err := a.Verify(t.Context(), r)
	if err != nil || p != want {
		t.Errorf("Verify of the literal header = %+v, %v; want %+v", p, err, want)
	}

	r = httptest.NewRequest(http.MethodGet, "/jobs", nil)
	r.Header.Set("Authorization", "Bearer s3cret")
	if _, err := a.Verify(t.Context(), r); !errors.Is(err, ErrUnauthenticated) {
		t.Errorf("Verify of another token = %v, want ErrUnauthenticated", err)
	}
}

func TestNewBearerAuthenticatorRejectsInvalidPrincipal(t *testing.T) {
	for name, p := range map[string]securityctx.Principal{
		"nil":     nil,
		"invalid": securityctx.System("bad name!"),
	} {
		a, err := NewBearerAuthenticator("s3cret", p)
		if a != nil || !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: NewBearerAuthenticator = %v, %v, want nil and ErrInvalid", name, a, err)
		}
	}
}

func TestBearerAuthenticatorWithInvalidPrincipalAuthenticatesNothing(t *testing.T) {
	a := &BearerAuthenticator{token: "s3cret", principal: securityctx.System("bad name!")}
	r := httptest.NewRequest(http.MethodGet, "/jobs", nil)
	if err := a.Sign(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	_, err := a.Verify(t.Context(), r)
	if !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("Verify = %v, want ErrUnauthenticated", err)
	}
	if !errors.Is(err, securityctx.ErrInvalidPrincipal) {
		t.Errorf("Verify = %v, want securityctx.ErrInvalidPrincipal", err)
	}
	if err.Error() == ErrUnauthenticated.Error() {
		t.Errorf("Verify error %q does not differ from the wrong-token error", err)
	}
	if strings.Contains(err.Error(), "bad name!") {
		t.Errorf("Verify error %q carries the configured service name", err)
	}
	r.Header.Set("Authorization", "Bearer wrong")
	if _, err := a.Verify(t.Context(), r); err != ErrUnauthenticated {
		t.Errorf("Verify with a wrong token = %v, want bare ErrUnauthenticated", err)
	}
}

func TestNoopAuthenticator(t *testing.T) {
	ctx := t.Context()
	var a Authenticator = NewNoopAuthenticator(securityctx.User("u1"))
	r := httptest.NewRequest(http.MethodGet, "/jobs", nil)
	if err := a.Sign(ctx, r); err != nil {
		t.Fatal(err)
	}
	if len(r.Header) != 0 {
		t.Errorf("Sign set headers %v", r.Header)
	}
	if p, err := a.Verify(ctx, r); err != nil || p != securityctx.User("u1") {
		t.Errorf("Verify = %+v, %v; want the Principal it holds", p, err)
	}
}

func TestNoopAuthenticatorAuthenticatesNothingWithoutAValidPrincipal(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/jobs", nil)
	for name, a := range map[string]Authenticator{
		"zero":    NoopAuthenticator{},
		"invalid": NewNoopAuthenticator(securityctx.System("bad name!")),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := a.Verify(t.Context(), r)
			if !errors.Is(err, ErrUnauthenticated) {
				t.Fatalf("Verify = %v, want ErrUnauthenticated", err)
			}
			if !errors.Is(err, securityctx.ErrInvalidPrincipal) {
				t.Errorf("Verify = %v, want securityctx.ErrInvalidPrincipal", err)
			}
			if err.Error() == ErrUnauthenticated.Error() {
				t.Errorf("Verify error %q does not differ from the wrong-token error", err)
			}
			if strings.Contains(err.Error(), "bad name!") {
				t.Errorf("Verify error %q carries the configured service name", err)
			}
		})
	}
}

// account is an application's own Principal.
type account struct{}

func (*account) Kind() securityctx.Kind { return securityctx.KindUser }

func (*account) ID() string { return "u1" }

func (*account) HasClaim(context.Context, securityctx.Claim) (bool, error) { return false, nil }

func TestAuthenticatorsVerifyAsTheApplicationsOwnPrincipal(t *testing.T) {
	want := &account{}
	bearer, err := NewBearerAuthenticator("s3cret", want)
	if err != nil {
		t.Fatal(err)
	}
	for name, a := range map[string]Authenticator{
		"bearer": bearer,
		"noop":   NewNoopAuthenticator(want),
	} {
		t.Run(name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/jobs", nil)
			if err := a.Sign(t.Context(), r); err != nil {
				t.Fatal(err)
			}
			p, err := a.Verify(t.Context(), r)
			if err != nil || p != securityctx.Principal(want) {
				t.Errorf("Verify = %v, %v; want the value the authenticator holds", p, err)
			}
		})
	}
}

var _ Authenticator = (*BearerAuthenticator)(nil)
var _ Authenticator = NoopAuthenticator{}
