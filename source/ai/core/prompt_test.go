package ai

import (
	"errors"
	"strings"
	"testing"
)

func TestPromptValidate(t *testing.T) {
	tests := []struct {
		name string
		p    Prompt
		bad  string // substring of the rule text; empty means valid
	}{
		{"nil", nil, ""},
		{"all cacheable", Prompt{{Cache: true}, {Cache: true}}, ""},
		{"none cacheable", Prompt{{}, {}}, ""},
		{"leading run", Prompt{{Cache: true}, {Cache: true}, {}}, ""},
		{"run broken", Prompt{{Cache: true}, {}, {Cache: true}}, "system block 2"},
		{"cacheable after uncacheable", Prompt{{}, {Cache: true}}, "system block 1"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.p.Validate()
			if tc.bad == "" {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				return
			}
			var e *Error
			if !errors.As(err, &e) || e.Kind != InvalidRequest {
				t.Fatalf("Validate() = %v, want *Error of kind InvalidRequest", err)
			}
			if !strings.Contains(err.Error(), tc.bad) {
				t.Fatalf("Validate() = %q, want it to mention %q", err, tc.bad)
			}
		})
	}
}

func TestPromptValidateErrorCarriesNoContent(t *testing.T) {
	const secret = "the-secret-prompt"
	err := Prompt{{Text: secret}, {Text: secret, Cache: true}}.Validate()
	if err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("Validate() = %v, want an error without content", err)
	}
}
