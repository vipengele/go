package resilience

import "time"

// Attempt is the outcome of one call of an operation by a policy.
type Attempt struct {
	// Number counts the calls of the operation within one Do, from 1. Zero means no attempt: an
	// Event whose Attempt has Number zero concerns no single call.
	Number int

	// Err is the error the call returned, nil on success.
	Err error

	// Duration is how long the call took, measured on the policy's clock.
	Duration time.Duration
}
