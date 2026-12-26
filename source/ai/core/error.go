package ai

import (
	"errors"
	"strconv"
	"time"
)

// Kind classifies an Error.
type Kind string

// The kinds of Error.
const (
	// RateLimited is the provider throttling the caller; RetryAfter may say when to try again.
	RateLimited Kind = "rate_limited"
	// Overloaded is the provider having no capacity.
	Overloaded Kind = "overloaded"
	// Unauthenticated is a missing, invalid or unauthorised credential.
	Unauthenticated Kind = "unauthenticated"
	// InvalidRequest is a request the provider, or a validation, rejects as malformed.
	InvalidRequest Kind = "invalid_request"
	// ContextTooLong is a request that does not fit the model's context window.
	ContextTooLong Kind = "context_too_long"
	// Refused is a request the provider refuses outright. A model declining inside a response is not an
	// error.
	Refused Kind = "refused"
	// Unavailable is the provider or the network failing to answer.
	Unavailable Kind = "unavailable"
	// Other is any failure no other kind describes.
	Other Kind = "other"
)

// Error is a failed model call. It carries the kind, the HTTP status when there was one (else 0), the
// provider's request id and, for a rate limit, how long the provider asks the caller to wait.
//
// Error() states the kind, the status, the request id and the text of a cause marked by [Printable], and
// never the text of any other Err: a cause from an adapter or an SDK may quote the prompt or the response.
// Err is for errors.Is and errors.As.
type Error struct {
	Kind       Kind
	Status     int
	RequestID  string
	RetryAfter time.Duration
	Err        error
}

// Error implements error. The only cause text it adds is that of the first error in Err's tree that
// [Printable] marked.
func (e *Error) Error() string {
	s := "ai: " + string(e.Kind)
	var p *printableError
	if errors.As(e.Err, &p) {
		s += ": " + p.Error()
	}
	if e.Status != 0 {
		s += " (status " + strconv.Itoa(e.Status) + ")"
	}
	if e.RequestID != "" {
		s += " (request " + strconv.Quote(e.RequestID) + ")"
	}
	return s
}

// Unwrap returns the cause.
func (e *Error) Unwrap() error { return e.Err }

// Printable marks the text of err as printed by [Error.Error] when err is the cause of an [*Error], or is
// wrapped by it. The result reads as err does, and errors.Is and errors.As reach err through it.
// Printable(nil) is nil.
//
// The text must carry no prompt or response content, since errors are logged. The whole of err.Error() is
// printed, the text of every error err wraps included, so the caller answers for those too: an adapter's or
// an SDK's error may quote the prompt.
func Printable(err error) error {
	if err == nil {
		return nil
	}
	return &printableError{err: err}
}

type printableError struct{ err error }

func (e *printableError) Error() string { return e.err.Error() }

func (e *printableError) Unwrap() error { return e.err }
