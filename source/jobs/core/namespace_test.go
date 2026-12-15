package core

import (
	"errors"
	"testing"
)

func TestNamespaceValidateAddress(t *testing.T) {
	tests := []struct {
		address string
		valid   bool
	}{
		{"https://worker.example/wake", true},
		{"http://localhost:8080", true},
		{"file:///etc/passwd", false},
		{"ftp://x", false},
		{"http://user:pw@host/", false},
		{"//host", false},
		{"not a url", false},
		{"https://", false},
	}
	for _, tt := range tests {
		t.Run(tt.address, func(t *testing.T) {
			err := Namespace{Name: "billing", Address: tt.address}.Validate()
			if tt.valid && err != nil {
				t.Errorf("Validate() = %v; want nil", err)
			}
			if !tt.valid && !errors.Is(err, ErrInvalid) {
				t.Errorf("Validate() = %v; want an error wrapping ErrInvalid", err)
			}
		})
	}
}
