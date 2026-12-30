package oauth

import (
	"context"
	"errors"
	"fmt"
)

// ErrStopped is the cause of the *httpclient.TokenEndpointError that Source.Token returns after Stop.
var ErrStopped = errors.New("the token source is stopped")

// A ConfigError is a setting that New, TokenSource, SignIn or Revoke refuses, before any request is
// sent.
type ConfigError struct {
	// Field names the setting that is wrong, such as "TokenURL".
	Field string

	// Reason says why the setting is refused.
	Reason string
}

// Error describes the refused setting.
func (e *ConfigError) Error() string {
	return fmt.Sprintf("oauth: invalid configuration: %s: %s", e.Field, e.Reason)
}

// An AuthorizationError is the provider's answer that it did not authorize the sign-in, for example
// because the person refused it.
type AuthorizationError struct {
	// Code is the error code of the callback when it is one of RFC 6749, section 4.1.2.1, such as
	// access_denied, and empty for any other.
	Code string
}

// Error names the code when there is one.
func (e *AuthorizationError) Error() string {
	if e.Code == "" {
		return "oauth: the provider did not authorize the sign-in"
	}

	return "oauth: the provider did not authorize the sign-in: " + e.Code
}

// authorizationErrorCode returns code when RFC 6749 defines it and "" otherwise, so a callback cannot
// put text of its own into an error.
func authorizationErrorCode(code string) string {
	switch code {
	case "invalid_request", "unauthorized_client", "access_denied", "unsupported_response_type",
		"invalid_scope", "server_error", "temporarily_unavailable":
		return code
	}

	return ""
}

// tokenErrorCode does the same for the codes httpclient.TokenRefusedError documents.
func tokenErrorCode(code string) string {
	switch code {
	case "invalid_request", "invalid_client", "invalid_grant", "unauthorized_client",
		"unsupported_grant_type", "invalid_scope":
		return code
	}

	return ""
}

// fixedError stands in for an error whose text can quote a request or a response. It keeps only whether
// that error was a timeout and whether it matched the end of a context.
type fixedError struct {
	text    string
	timeout bool
	ended   error
}

// fixedCause returns a fixedError for err, the error of a send under ctx.
func fixedCause(ctx context.Context, err error, text string) error {
	// net/http fails a send with the cause of ctx alone, which need not match ctx.Err().
	if ctx.Err() != nil && errors.Is(err, context.Cause(ctx)) {
		err = ctx.Err()
	}

	fixed := &fixedError{text: text}

	var t interface{ Timeout() bool }
	fixed.timeout = errors.As(err, &t) && t.Timeout()

	for _, end := range []error{context.DeadlineExceeded, context.Canceled} {
		if errors.Is(err, end) {
			fixed.ended = end
		}
	}

	return fixed
}

func (e *fixedError) Error() string { return e.text }
func (e *fixedError) Timeout() bool { return e.timeout }
func (e *fixedError) Unwrap() error { return e.ended }
