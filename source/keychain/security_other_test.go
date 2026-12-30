//go:build !darwin

package keychain_test

import (
	"errors"
	"testing"

	"go.vipengele.org/keychain"
)

func TestEveryCallIsUnsupported(t *testing.T) {
	t.Parallel()

	s, err := keychain.New()
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// The empty names show that the system is reported before any other mistake.
	_, getErr := s.Get(t.Context(), "", "")
	for op, err := range map[string]error{
		"Set":    s.Set(t.Context(), "", "", ""),
		"Get":    getErr,
		"Delete": s.Delete(t.Context(), "", ""),
	} {
		if !errors.Is(err, keychain.ErrUnsupported) {
			t.Errorf("%s = %v, want ErrUnsupported", op, err)
		}
	}
}
