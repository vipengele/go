package core

import (
	"encoding/json"
	"time"
)

// DefaultMaxHeartbeatBytes is the largest Heartbeat payload the service accepts.
const DefaultMaxHeartbeatBytes = 4 << 10

// AttemptOutcome is how an Attempt ended. It is empty while the Attempt is open.
type AttemptOutcome string

// The outcomes of an Attempt.
const (
	// OutcomeSucceeded means the Task ran to completion.
	OutcomeSucceeded AttemptOutcome = "succeeded"
	// OutcomeRetried means the Attempt failed and another is scheduled.
	OutcomeRetried AttemptOutcome = "retried"
	// OutcomeFailed means the Attempt failed and the Task has no Attempts left.
	OutcomeFailed AttemptOutcome = "failed"
	// OutcomeTimedOut means the Lease lapsed before the Attempt reported.
	OutcomeTimedOut AttemptOutcome = "timed_out"
)

// Attempt is one claim of a Task. It holds the Lease, the outcome, the error and the last
// Heartbeat.
type Attempt struct {
	// Number is the 1-based ordinal of the Attempt within its Task.
	Number int
	// ClaimRequestID is the idempotency token of the claim; a repeated claim carrying it returns
	// this Attempt.
	ClaimRequestID string
	// Started is when the Task was claimed.
	Started time.Time
	// LeaseUntil is when the Lease lapses unless a Heartbeat extends it: from this instant on, the
	// Lease is lapsed.
	LeaseUntil time.Time
	// Ended is when the Attempt ended; zero while the Attempt is open.
	Ended time.Time
	// Outcome is how the Attempt ended; empty while the Attempt is open.
	Outcome AttemptOutcome
	// Error is the failure message of an Attempt that did not succeed.
	Error string
	// Heartbeat is the last Heartbeat, nil when there is none.
	Heartbeat *Heartbeat
}

// Open reports whether the Attempt has not ended.
func (a Attempt) Open() bool { return a.Ended.IsZero() }

// Heartbeat is the progress a Job worker reports during an Attempt.
type Heartbeat struct {
	At time.Time
	// Payload is at most DefaultMaxHeartbeatBytes.
	Payload json.RawMessage
}
