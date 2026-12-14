package httpclient

import (
	"context"
	"net/http"

	"go.vipengele.org/resilience"
)

// limiterPolicy returns the rate limiter that admits req.
type limiterPolicy func(req *http.Request) (*resilience.RateLimiter, error)

// RateLimiterFilter returns a Filter, placed at OrderRateLimiter, that sends each
// request through one call of p's Do, which takes one permit. p is what resilience.NewRateLimiter
// returned, or a policy a resilience.PolicySet holds for the rate-limiter kind; it returns a
// *ConfigError when p is nil or is not a *resilience.RateLimiter.
//
// The Filter is named "<name>/rate-limiter" for a p named <name>, or p's name when it already ends in
// "/rate-limiter", as a resilience.PolicySet names its policies, so a policy of another kind
// sharing p's name keeps its own Filter in the chain.
//
// A request the limiter refuses, with a *resilience.RefusalError for resilience.ReasonRateLimit,
// or whose context ends while it waits for a permit, fails with that error and a nil response,
// its body closed and nothing sent. Any other request returns what the Transport the Filter wraps
// returns, whatever the status.
func RateLimiterFilter(p resilience.Policy) (Filter, error) {
	l, err := asRateLimiter(p)
	if err != nil {
		return nil, err
	}

	return newRateLimiterFilter(filterName(l.Name(), "rate-limiter"), func(*http.Request) (*resilience.RateLimiter, error) { return l, nil }), nil
}

// RateLimiterFilterBy returns a Filter, named "rate-limiter" and placed at OrderRateLimiter, that
// sends each request as RateLimiterFilter does, through the rate limiter set holds under namer's
// name for the request, resolved with resilience.Get when the request is sent. A request whose
// name is empty, or whose policy Get refuses, fails with Get's error and is not sent. It returns a
// *ConfigError when set or namer is nil.
func RateLimiterFilterBy(set *resilience.PolicySet, namer func(*http.Request) string) (Filter, error) {
	if set == nil {
		return nil, &ConfigError{Field: "PolicySet", Reason: "is nil"}
	}

	if namer == nil {
		return nil, &ConfigError{Field: "Namer", Reason: "is nil"}
	}

	return newRateLimiterFilter("rate-limiter", func(req *http.Request) (*resilience.RateLimiter, error) {
		p, err := resilience.Get[resilience.RateLimitConfig](set, namer(req))
		if err != nil {
			return nil, err
		}

		return asRateLimiter(p)
	}), nil
}

// asRateLimiter returns p as a rate limiter, and a *ConfigError when p is nil or of another kind.
func asRateLimiter(p resilience.Policy) (*resilience.RateLimiter, error) {
	if p == nil {
		return nil, &ConfigError{Field: "Policy", Reason: "is nil"}
	}

	l, ok := p.(*resilience.RateLimiter)
	if !ok {
		return nil, &ConfigError{Field: "Policy", Reason: "is not a *resilience.RateLimiter"}
	}

	if l == nil {
		return nil, &ConfigError{Field: "Policy", Reason: "is nil"}
	}

	return l, nil
}

// newRateLimiterFilter returns the rate-limiting Filter called name, which sends each request
// through the limiter that limiter resolves for it.
func newRateLimiterFilter(name string, limiter limiterPolicy) Filter {
	return NewFilter(name, OrderRateLimiter, func(next Transport) Transport {
		return TransportFunc(func(req *http.Request) (*http.Response, error) {
			l, err := limiter(req)
			if err != nil {
				closeRequestBody(req)

				return nil, err
			}

			var (
				resp *http.Response
				sent bool
			)

			err = l.Do(req.Context(), func(context.Context) error {
				sent = true

				var rtErr error
				resp, rtErr = next.RoundTrip(req)

				return rtErr
			})

			if !sent {
				closeRequestBody(req)

				return nil, err
			}

			return resp, err
		})
	})
}
