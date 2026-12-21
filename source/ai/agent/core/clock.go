package agent

import (
	"context"
	"time"
)

// Clock is the time a Store reads. A Store takes a Clock when it is built and uses it for every
// expiry of a Claim and of a delivery lease, so a test controls time without sleeping.
// Sleep returns nil after d has elapsed and the context's error when ctx ends first.
type Clock interface {
	Now() time.Time
	Sleep(ctx context.Context, d time.Duration) error
}
