package resilience

// Kind names one kind of policy a PolicySet creates.
type Kind string

const (
	// KindRetry is the kind of the policy NewRetry returns.
	KindRetry Kind = "retry"

	// KindCircuitBreaker is the kind of the policy NewCircuitBreaker returns.
	KindCircuitBreaker Kind = "circuit-breaker"

	// KindRateLimiter is the kind of the policy NewRateLimiter returns.
	KindRateLimiter Kind = "rate-limiter"

	// KindTimeout is the kind of the policy NewTimeout returns.
	KindTimeout Kind = "timeout"

	// KindBulkhead is the kind of the policy NewBulkhead returns.
	KindBulkhead Kind = "bulkhead"
)

// pipelineOrder returns the kinds in the order a pipeline nests them, outermost first.
func pipelineOrder() []Kind {
	return []Kind{KindRetry, KindCircuitBreaker, KindRateLimiter, KindTimeout, KindBulkhead}
}
