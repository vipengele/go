package conversational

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
	// InvalidRequest is a request the provider, or Request.Validate, rejects as malformed.
	InvalidRequest Kind = "invalid_request"
	// ContextTooLong is a conversation that does not fit the model's context window.
	ContextTooLong Kind = "context_too_long"
	// Refused is a request the provider refuses outright. A model declining inside a response is the
	// StopReason StopRefusal.
	Refused Kind = "refused"
	// Unavailable is the provider or the network failing to answer.
	Unavailable Kind = "unavailable"
	// Other is any failure no other kind describes.
	Other Kind = "other"
)

// Error is a failed model call. It carries the kind, the HTTP status when there was one (else 0), the
// provider's request id and, for a rate limit, how long the provider asks the caller to wait.
//
// Error() states the kind, the status and the request id only, and never the text of Err: a cause from an
// adapter or an SDK may quote the prompt or the response. Err is for errors.Is and errors.As.
type Error struct {
	Kind       Kind
	Status     int
	RequestID  string
	RetryAfter time.Duration
	Err        error
}

// Error implements error. The only cause text it adds is that of Request.Validate, which names the rule
// broken and never the content.
func (e *Error) Error() string {
	s := "conversational: " + string(e.Kind)
	var v invalidError
	if errors.As(e.Err, &v) {
		s += ": " + string(v)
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

// invalidError is the cause of an InvalidRequest from Request.Validate. Its text is built from positions and
// tool names, never from prompt or message content.
type invalidError string

func (e invalidError) Error() string { return string(e) }
