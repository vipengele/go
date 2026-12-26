package ai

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
		{"kind only", &Error{Kind: Other}, "ai: other"},
		{"status", &Error{Kind: Overloaded, Status: 529}, "ai: overloaded (status 529)"},
		{"status and request", &Error{Kind: Refused, Status: 400, RequestID: "req_1"},
			"ai: refused (status 400) (request \"req_1\")"},
		{"request with newline", &Error{Kind: Other, RequestID: "a\nb"},
			"ai: other (request \"a\\nb\")"},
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

func TestPrintableCauseIsPrinted(t *testing.T) {
	marked := Printable(errors.New("rule broken"))
	tests := []struct {
		name  string
		cause error
		want  string
	}{
		{"marked", marked, "ai: invalid_request: rule broken (status 400)"},
		{"marked under unmarked", fmt.Errorf("the-secret-prompt: %w", marked),
			"ai: invalid_request: rule broken (status 400)"},
		{"marked beside unmarked", errors.Join(errors.New("the-secret-prompt"), marked),
			"ai: invalid_request: rule broken (status 400)"},
		{"wrapped text under the mark", Printable(fmt.Errorf("rule: %w", io.ErrUnexpectedEOF)),
			"ai: invalid_request: rule: unexpected EOF (status 400)"},
		{"unmarked", errors.New("the-secret-prompt"), "ai: invalid_request (status 400)"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := &Error{Kind: InvalidRequest, Status: 400, Err: tc.cause}
			if got := err.Error(); got != tc.want {
				t.Fatalf("Error() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestPrintableKeepsTheCause(t *testing.T) {
	cause := &UnknownContentError{Type: "video"}
	marked := Printable(fmt.Errorf("rule: %w", cause))
	for _, err := range []error{marked, &Error{Kind: InvalidRequest, Err: marked}} {
		var got *UnknownContentError
		if !errors.Is(err, cause) || !errors.As(err, &got) || got != cause {
			t.Errorf("errors.Is and errors.As do not reach the cause through %v", err)
		}
	}
	if got, want := marked.Error(), `rule: ai: unknown content type "video"`; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
}

func TestPrintableNil(t *testing.T) {
	if err := Printable(nil); err != nil {
		t.Fatalf("Printable(nil) = %v, want nil", err)
	}
}
