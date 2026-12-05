package jsonschema

import (
	"errors"
	"fmt"
	"reflect"
	"testing"
)

func TestErrorMessage(t *testing.T) {
	typ := reflect.TypeOf(make(chan int))
	tests := []struct {
		name string
		err  *Error
		want string
	}{
		{"with a path", &Error{Type: typ, Path: "Ledger.Entries", Reason: "channels have no JSON form"},
			"jsonschema: Ledger.Entries: chan int: channels have no JSON form"},
		{"without a path", &Error{Type: typ, Reason: "channels have no JSON form"},
			"jsonschema: chan int: channels have no JSON form"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.err.Error(); got != tt.want {
				t.Fatalf("Error() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestErrorIsFoundByErrorsAs(t *testing.T) {
	wrapped := fmt.Errorf("generate: %w", &Error{Type: reflect.TypeOf(0), Reason: "r"})
	var target *Error
	if !errors.As(wrapped, &target) {
		t.Fatal("errors.As did not find *Error")
	}
	if target.Reason != "r" {
		t.Fatalf("Reason = %q", target.Reason)
	}
}
