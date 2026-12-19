package conversational

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"
)

func TestErrorUnwrap(t *testing.T) {
	var err error = &Error{Kind: RateLimited, Status: 429, RetryAfter: time.Second, Err: io.ErrUnexpectedEOF}
	err = fmt.Errorf("call: %w", err)

	var e *Error
	if !errors.As(err, &e) || e.Kind != RateLimited || e.RetryAfter != time.Second {
		t.Fatalf("errors.As = %+v", e)
	}
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal("errors.Is does not reach the cause")
	}
}

func TestErrorText(t *testing.T) {
	tests := []struct {
		name string
		err  *Error
		want string
	}{
		{"kind only", &Error{Kind: Other}, "conversational: other"},
		{"status", &Error{Kind: Overloaded, Status: 529}, "conversational: overloaded (status 529)"},
		{"status and request", &Error{Kind: Refused, Status: 400, RequestID: "req_1"},
			"conversational: refused (status 400) (request \"req_1\")"},
		{"request with newline", &Error{Kind: Other, RequestID: "a\nb"},
			"conversational: other (request \"a\\nb\")"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.err.Error(); got != tc.want {
				t.Fatalf("Error() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestErrorTextOmitsCause(t *testing.T) {
	err := &Error{Kind: InvalidRequest, Status: 400, Err: errors.New("bad input: the-secret-prompt")}
	if strings.Contains(err.Error(), "the-secret-prompt") {
		t.Fatalf("Error() = %q, carries the cause text", err)
	}
}
