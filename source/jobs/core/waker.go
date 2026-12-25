package core

import (
	"context"
	"encoding/json"
	"time"
)

// Waker registers Wake-ups and cancels them. It holds timers, never state: what a delivery acts
// on is in the Store.
type Waker interface {
	// Register schedules w and returns the handle that cancels it. An error means nothing was
	// registered. A Waker with a MaxAhead refuses an At further ahead than it with an error
	// wrapping ErrInvalid; the text the Waker wraps into it never reaches the client.
	Register(ctx context.Context, w Wakeup) (Handle, error)
	// Cancel deletes the Wake-up with the handle. A Wake-up that has already run, been cancelled
	// or never existed is a success.
	Cancel(ctx context.Context, h Handle) error
	// MaxAhead is how far ahead of now a Wake-up may be registered; 0 means unlimited. A
	// non-zero MaxAhead is at least max(MaxTimeout, MaxBackoff), so every spec that passes
	// Validate can register a Wake-up at its Lease expiry and at its retry backoff. It leaves no
	// room for a skew added to the Lease expiry: a caller that adds one registers the Wake-up no
	// later than now+MaxAhead, and a delivery that then finds the Task still leased registers the
	// next one.
	MaxAhead() time.Duration
}

// Handle identifies a registered Wake-up to Waker.Cancel. Only the Waker that returned it reads
// it.
type Handle string

// Wakeup is a delivery the Waker makes at a time: a POST of Body to Target.
type Wakeup struct {
	// Target is the full URL the delivery is posted to, built by the service.
	Target string
	// Body is the JSON request body; a WakeupRequest for a Task.
	Body json.RawMessage
	// At is when the delivery is due.
	At time.Time
	// Deadline is how long one delivery may take to be answered; zero means the Waker's default.
	Deadline time.Duration
}
