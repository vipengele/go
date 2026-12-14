package httpclient

import (
	"fmt"
	"net/http"

	"go.vipengele.org/resilience"
)

// WithPolicySet adds a Filter for each kind of policy set holds under name: the kinds configured
// for name, a nil modifier included, and the kinds already created under it, as
// resilience.PolicySet.Kinds lists them when the option is applied. A kind created under name
// afterwards is not added. Each policy is taken with resilience.Get, which creates it in set, and
// becomes the Filter its kind's constructor returns (RetryFilter, CircuitBreakerFilter,
// RateLimiterFilter, TimeoutFilter or BulkheadFilter), named after the policy, "<name>/<kind>",
// and placed at that kind's order.
//
// New and With return a *ConfigError when set is nil, when name is empty or has no kind, or when a
// policy cannot be taken or made a Filter. Using the option again with the same name replaces its
// Filters. Two names, or a Filter of the same kind added otherwise, such as by WithPolicySetBy,
// put two Filters on one order, which New and With refuse with a *DuplicateOrderError.
func WithPolicySet(set *resilience.PolicySet, name string) Option {
	return func(c *config) {
		filters, err := setFilters(set, name)
		if err != nil {
			c.errs = append(c.errs, err)

			return
		}

		for _, f := range filters {
			c.chain.Add(f)
		}
	}
}

// WithPolicySetBy adds a Filter for each of kinds that sends each request through the policy of
// that kind set holds under namer's name for the request, resolved when the request is sent: the
// Filter of RetryFilterBy, CircuitBreakerFilterBy, RateLimiterFilterBy, TimeoutFilterBy or
// BulkheadFilterBy, named after its kind ("retry", "circuit-breaker", "rate-limiter", "timeout",
// "bulkhead"). A request whose name is empty fails and is not sent.
//
// Each name namer returns creates its policies in set, which keeps them, so a namer returning
// unbounded values, such as a full URL, grows set without limit; a namer names a host or a
// service. A host namer is bounded only when the program chooses the hosts, for example through
// WithBaseURL; a namer fed URLs the caller does not control maps them to a fixed set of names
// with a shared fallback, and normalises the host (lower case, no port), since a name that varies
// by case or port gets its own policies and defeats per-host throttling.
//
// New and With return a *ConfigError when set or namer is nil, when kinds is empty or holds a kind
// that is not one of the five. A Filter replaces one added before it under the same name, so a
// kind given twice keeps the later Filter and a second use of the option retargets the kinds it
// names, which is how Client.With moves a Client to another set or namer. A Filter of the same
// kind added otherwise, such as by WithPolicySet, puts two Filters on one order, which New and
// With refuse with a *DuplicateOrderError.
func WithPolicySetBy(set *resilience.PolicySet, namer func(*http.Request) string, kinds ...resilience.Kind) Option {
	return func(c *config) {
		filters, err := setFiltersBy(set, namer, kinds)
		if err != nil {
			c.errs = append(c.errs, err)

			return
		}

		for _, f := range filters {
			c.chain.Add(f)
		}
	}
}

// setFilters returns the Filters of the policies set holds under name, in pipeline order, or the
// *ConfigError of the first that cannot be made.
func setFilters(set *resilience.PolicySet, name string) ([]Filter, error) {
	if set == nil {
		return nil, &ConfigError{Field: "PolicySet", Reason: "is nil"}
	}

	if name == "" {
		return nil, &ConfigError{Field: "PolicySet.Name", Reason: "is empty"}
	}

	kinds := set.Kinds(name)
	if len(kinds) == 0 {
		return nil, &ConfigError{Field: "PolicySet.Name", Reason: "no kind is configured or created under " + name}
	}

	filters := make([]Filter, 0, len(kinds))

	for _, kind := range kinds {
		var (
			f   Filter
			err error
		)

		switch kind {
		case resilience.KindRetry:
			f, err = setFilter[resilience.RetryConfig](set, name, func(p resilience.Policy) (Filter, error) {
				return RetryFilter(p)
			})
		case resilience.KindCircuitBreaker:
			f, err = setFilter[resilience.CircuitConfig](set, name, CircuitBreakerFilter)
		case resilience.KindRateLimiter:
			f, err = setFilter[resilience.RateLimitConfig](set, name, RateLimiterFilter)
		case resilience.KindTimeout:
			f, err = setFilter[resilience.TimeoutConfig](set, name, TimeoutFilter)
		case resilience.KindBulkhead:
			f, err = setFilter[resilience.BulkheadConfig](set, name, BulkheadFilter)
		default:
			err = unknownKind(kind)
		}

		if err != nil {
			return nil, err
		}

		filters = append(filters, f)
	}

	return filters, nil
}

// setFilter returns the Filter newFilter makes of the policy of the kind C configures under name,
// taken from set with resilience.Get. A refusal of Get is returned as a *ConfigError.
func setFilter[C resilience.Config](set *resilience.PolicySet, name string, newFilter func(resilience.Policy) (Filter, error)) (Filter, error) {
	p, err := resilience.Get[C](set, name)
	if err != nil {
		return nil, &ConfigError{Field: "PolicySet", Reason: err.Error()}
	}

	return newFilter(p)
}

// setFiltersBy returns the Filters of kinds that resolve their policies in set by namer, in the
// order of kinds, or the *ConfigError of the first that cannot be made.
func setFiltersBy(set *resilience.PolicySet, namer func(*http.Request) string, kinds []resilience.Kind) ([]Filter, error) {
	if len(kinds) == 0 {
		return nil, &ConfigError{Field: "PolicySet.Kinds", Reason: "is empty"}
	}

	filters := make([]Filter, 0, len(kinds))

	for _, kind := range kinds {
		var (
			f   Filter
			err error
		)

		switch kind {
		case resilience.KindRetry:
			f, err = RetryFilterBy(set, namer)
		case resilience.KindCircuitBreaker:
			f, err = CircuitBreakerFilterBy(set, namer)
		case resilience.KindRateLimiter:
			f, err = RateLimiterFilterBy(set, namer)
		case resilience.KindTimeout:
			f, err = TimeoutFilterBy(set, namer)
		case resilience.KindBulkhead:
			f, err = BulkheadFilterBy(set, namer)
		default:
			err = unknownKind(kind)
		}

		if err != nil {
			return nil, err
		}

		filters = append(filters, f)
	}

	return filters, nil
}

// unknownKind returns the *ConfigError for a kind that is not one of the five.
func unknownKind(kind resilience.Kind) error {
	return &ConfigError{Field: "PolicySet.Kinds", Reason: fmt.Sprintf("kind %q is not a policy kind", kind)}
}
