package core

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestBearerAuthenticator(t *testing.T) {
	ctx := t.Context()
	a, err := NewBearerAuthenticator("s3cret")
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
	if err != nil || p.Subject != BearerSubject {
		t.Errorf("Verify of a signed request = %+v, %v", p, err)
	}

	r.Header.Set("Authorization", "bearer s3cret")
	if _, err := a.Verify(ctx, r); err != nil {
		t.Errorf("Verify with a lower-case scheme: %v", err)
	}

	for name, header := range map[string]string{
		"missing":      "",
		"wrong token":  "Bearer other",
		"prefix":       "Bearer s3cre",
		"wrong scheme": "Basic s3cret",
		"no token":     "Bearer",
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
	if a, err := NewBearerAuthenticator(""); !errors.Is(err, ErrInvalid) || a != nil {
		t.Errorf("NewBearerAuthenticator(\"\") = %v, %v; want nil, ErrInvalid", a, err)
	}
}

func TestNoopAuthenticator(t *testing.T) {
	ctx := t.Context()
	var a Authenticator = NoopAuthenticator{}
	r := httptest.NewRequest(http.MethodGet, "/jobs", nil)
	if err := a.Sign(ctx, r); err != nil {
		t.Fatal(err)
	}
	if len(r.Header) != 0 {
		t.Errorf("Sign set headers %v", r.Header)
	}
	if p, err := a.Verify(ctx, r); err != nil || p != (Principal{}) {
		t.Errorf("Verify = %+v, %v; want the zero Principal", p, err)
	}
}

var _ Authenticator = (*BearerAuthenticator)(nil)
