package httpclient

import (
	"context"
	"net/http"

	"go.vipengele.org/resilience"
)

// breakerPolicy returns the circuit breaker that guards req.
type breakerPolicy func(req *http.Request) (*resilience.CircuitBreaker, error)

// CircuitBreakerFilter returns a Filter, placed at OrderCircuitBreaker, that
// sends each request through one call of p's Do. p is what resilience.NewCircuitBreaker returned,
// or a policy a resilience.PolicySet holds for the circuit-breaker kind; it returns a *ConfigError
// when p is nil or is not a *resilience.CircuitBreaker.
//
// The Filter is named "<name>/circuit-breaker" for a p named <name>, or p's name when it already ends in
// "/circuit-breaker", as a resilience.PolicySet names its policies, so a policy of another kind
// sharing p's name keeps its own Filter in the chain.
//
// The breaker counts an error from the Transport the Filter wraps, and a response of status 5xx,
// 408 or 429, as a failure, unless p's failure predicate says otherwise. A response of such a
// status is returned unchanged with a nil error, so the terminals report its status. A refusal of
// the breaker, a *resilience.RefusalError for resilience.ReasonCircuitOpen, is returned with a nil
// response and the request body closed, and nothing is sent. The Filter records the breaker's
// state after the call under CircuitState in the request's Attributes.
func CircuitBreakerFilter(p resilience.Policy) (Filter, error) {
	b, err := asCircuitBreaker(p)
	if err != nil {
		return nil, err
	}

	return newCircuitBreakerFilter(filterName(b.Name(), "circuit-breaker"), func(*http.Request) (*resilience.CircuitBreaker, error) { return b, nil }), nil
}

// CircuitBreakerFilterBy returns a Filter, named "circuit-breaker" and placed at
// OrderCircuitBreaker, that sends each request as CircuitBreakerFilter does, through the circuit
// breaker set holds under namer's name for the request, resolved with resilience.Get when the
// request is sent. A request whose name is empty, or whose policy Get refuses, fails with Get's
// error and is not sent. It returns a *ConfigError when set or namer is nil.
func CircuitBreakerFilterBy(set *resilience.PolicySet, namer func(*http.Request) string) (Filter, error) {
	if set == nil {
		return nil, &ConfigError{Field: "PolicySet", Reason: "is nil"}
	}

	if namer == nil {
		return nil, &ConfigError{Field: "Namer", Reason: "is nil"}
	}

	return newCircuitBreakerFilter("circuit-breaker", func(req *http.Request) (*resilience.CircuitBreaker, error) {
		p, err := resilience.Get[resilience.CircuitConfig](set, namer(req))
		if err != nil {
			return nil, err
		}

		return asCircuitBreaker(p)
	}), nil
}

// asCircuitBreaker returns p as a circuit breaker, and a *ConfigError when p is nil or of another
// kind.
func asCircuitBreaker(p resilience.Policy) (*resilience.CircuitBreaker, error) {
	if p == nil {
		return nil, &ConfigError{Field: "Policy", Reason: "is nil"}
	}

	b, ok := p.(*resilience.CircuitBreaker)
	if !ok {
		return nil, &ConfigError{Field: "Policy", Reason: "is not a *resilience.CircuitBreaker"}
	}

	if b == nil {
		return nil, &ConfigError{Field: "Policy", Reason: "is nil"}
	}

	return b, nil
}

// newCircuitBreakerFilter returns the circuit-breaking Filter called name, which sends each
// request through the breaker that breaker resolves for it.
func newCircuitBreakerFilter(name string, breaker breakerPolicy) Filter {
	return NewFilter(name, OrderCircuitBreaker, func(next Transport) Transport {
		return TransportFunc(func(req *http.Request) (*http.Response, error) {
			b, err := breaker(req)
			if err != nil {
				closeRequestBody(req)

				return nil, err
			}

			var (
				resp *http.Response
				sent bool
			)

			// A response of a failed status is reported to the breaker as an attemptStatusError,
			// which its default failure predicate counts, and is returned to the caller as it is.
			err = b.Do(req.Context(), func(context.Context) error {
				sent = true

				r, err := next.RoundTrip(req)
				if err != nil {
					return withContextError(req.Context(), err)
				}

				if r == nil {
					return errNilResponse()
				}

				resp = r
				if failedStatus(r.StatusCode) {
					return attemptStatusError{code: r.StatusCode}
				}

				return nil
			})

			setCircuitState(AttributesFrom(req.Context()), b.State())

			if resp != nil {
				return resp, nil
			}

			if !sent {
				closeRequestBody(req)
			}

			return nil, err
		})
	})
}
