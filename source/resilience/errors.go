package resilience

import (
	"context"
	"fmt"
)

// Reason says why a policy refused a call. It is an open set: the constants below name the
// refusals of the policies in this package, and a policy elsewhere defines its own Reason value
// without changing the type.
type Reason string

const (
	// ReasonTimeout is the refusal of a call whose deadline passed before it returned. A
	// *RefusalError with this Reason also matches context.DeadlineExceeded under errors.Is.
	ReasonTimeout Reason = "timeout"

	// ReasonCircuitOpen is the refusal of a call while a circuit breaker is open.
	ReasonCircuitOpen Reason = "circuit open"

	// ReasonRateLimit is the refusal of a call over a rate limiter's limit.
	ReasonRateLimit Reason = "rate limit"

	// ReasonBulkheadFull is the refusal of a call while a bulkhead has no free slot.
	ReasonBulkheadFull Reason = "bulkhead full"
)

// RefusalError reports that a policy did not let a call complete: it refused to start the call,
// or abandoned it, for the stated Reason. It is never the error the call itself returned, which a
// policy passes through unchanged. Find it with errors.As, never by its message.
type RefusalError struct {
	// Policy is the Name of the refusing policy.
	Policy string

	// Reason says why the policy refused the call.
	Reason Reason
}

// NewRefusal returns a *RefusalError of the named policy for reason.
func NewRefusal(policy string, reason Reason) *RefusalError {
	return &RefusalError{Policy: policy, Reason: reason}
}

// Error names the policy and the reason.
func (e *RefusalError) Error() string {
	return fmt.Sprintf("resilience: %s refused the call: %s", e.Policy, e.Reason)
}

// Is reports whether a refusal for ReasonTimeout is matched against context.DeadlineExceeded,
// so code that tests for an expired deadline treats a timeout refusal as one. It is Is rather
// than Unwrap because the refusal wraps no error: a refusal for any other Reason matches nothing
// but itself.
func (e *RefusalError) Is(target error) bool {
	return e.Reason == ReasonTimeout && target == context.DeadlineExceeded
}

// ConfigError reports an option a policy constructor rejected. A constructor returns it instead
// of panicking, and returns no policy alongside it. Find it with errors.As, never by its message.
type ConfigError struct {
	// Policy is the name of the policy whose constructor rejected the option.
	Policy string

	// Option names the rejected option, such as "WithClock".
	Option string

	// Message says what is wrong with the option's value.
	Message string
}

// NewConfigError returns a *ConfigError of the named policy, for option, saying message.
func NewConfigError(policy, option, message string) *ConfigError {
	return &ConfigError{Policy: policy, Option: option, Message: message}
}

// Error names the policy and the option and carries the message.
func (e *ConfigError) Error() string {
	return fmt.Sprintf("resilience: %s: invalid option %s: %s", e.Policy, e.Option, e.Message)
}
