package resilience

import (
	"context"
	"time"
)

// CallOverridesVisible reports whether ctx carries a retry call override.
func CallOverridesVisible(ctx context.Context) bool {
	fp, _ := ctx.Value(retryPredicateKey{}).(func(Attempt) bool)
	fd, _ := ctx.Value(retryDelayKey{}).(func(Attempt) (time.Duration, bool))
	return fp != nil || fd != nil
}
