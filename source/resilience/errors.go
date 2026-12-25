package resilience

import (
	"context"
	"fmt"
	"time"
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

	// ReasonBulkheadFull is the refusal of a call that finds a bulkhead with no free place and no
	// room in its queue.
	ReasonBulkheadFull Reason = "bulkhead full"

	// ReasonBulkheadWait is the refusal of a queued call whose wait for a place in a bulkhead ran
	// out.
	ReasonBulkheadWait Reason = "bulkhead wait"
)

// RefusalError reports that a policy did not let a call complete: it refused to start the call,
// or abandoned it, for the stated Reason. It is never the error the call itself returned, which a
// policy passes through unchanged. Find it with errors.As, never by its message.
type RefusalError struct {
	// Policy is the Name of the refusing policy.
	Policy string

	// Reason says why the policy refused the call.
	Reason Reason

	// RetryAfter is how long the caller should wait before the policy may admit a call again,
	// zero when the policy cannot say or the refusal has no such wait.
	RetryAfter time.Duration

	// Permits is a count of permits: in a refusal by a bulkhead, how many it allows at once
	// (MaxConcurrent); in one by a rate limiter, how many the refused call asked for. It is zero
	// when the refusal is not about a count of permits.
	Permits int
}

// NewRefusal returns a *RefusalError of the named policy for reason.
func NewRefusal(policy string, reason Reason) *RefusalError {
	return &RefusalError{Policy: policy, Reason: reason}
}

// Error names the policy and the reason, followed by ", retry after <d>" when RetryAfter is not
// zero and " (<n> permits)" when Permits is not zero.
func (e *RefusalError) Error() string {
	msg := fmt.Sprintf("resilience: %s refused the call: %s", e.Policy, e.Reason)
	if e.RetryAfter != 0 {
		msg += ", retry after " + e.RetryAfter.String()
	}
	if e.Permits != 0 {
		msg += fmt.Sprintf(" (%d permits)", e.Permits)
	}
	return msg
}

// Is reports whether a refusal for ReasonTimeout is matched against context.DeadlineExceeded,
// so code that tests for an expired deadline treats a timeout refusal as one. It is Is rather
// than Unwrap because the refusal wraps no error: a refusal for any other Reason matches nothing
// but itself.
func (e *RefusalError) Is(target error) bool {
	return e.Reason == ReasonTimeout && target == context.DeadlineExceeded
}

// ConfigError reports an invalid argument or option of a policy or of its set. A constructor
// returns it instead of panicking, and returns no policy alongside it; a method such as a rate
// limiter's Acquire returns it for an argument outside its range. Find it with errors.As, never by
// its message.
type ConfigError struct {
	// Policy is the name of the policy whose constructor rejected the option.
	Policy string

	// Option names the rejected option or argument, such as "WithClock".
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
