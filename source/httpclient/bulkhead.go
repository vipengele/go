package httpclient

import (
	"net/http"

	"go.vipengele.org/resilience"
)

// bulkheadPolicy returns the bulkhead that admits req.
type bulkheadPolicy func(req *http.Request) (*resilience.Bulkhead, error)

// BulkheadFilter returns a Filter, placed at OrderBulkhead, that takes a place in
// p for each request and holds it until the response body is closed. p is what
// resilience.NewBulkhead returned, or a policy a resilience.PolicySet holds for the bulkhead kind;
// it returns a *ConfigError when p is nil or is not a *resilience.Bulkhead.
//
// The Filter is named "<name>/bulkhead" for a p named <name>, or p's name when it already ends in
// "/bulkhead", as a resilience.PolicySet names its policies, so a policy of another kind
// sharing p's name keeps its own Filter in the chain.
//
// The Filter holds the place with p's Acquire rather than Do, since Do frees the place as soon as
// the call returns, while the response body is still being read. A request that gets no place,
// with a *resilience.RefusalError for resilience.ReasonBulkheadFull or ReasonBulkheadWait, or whose
// context ends while it waits in the queue, fails with that error and a nil response, its body
// closed and nothing sent. A request the Transport the Filter wraps fails, or answers without a
// response body, gives its place back at once.
func BulkheadFilter(p resilience.Policy) (Filter, error) {
	b, err := asBulkhead(p)
	if err != nil {
		return nil, err
	}

	return newBulkheadFilter(filterName(b.Name(), "bulkhead"), func(*http.Request) (*resilience.Bulkhead, error) { return b, nil }), nil
}

// BulkheadFilterBy returns a Filter, named "bulkhead" and placed at OrderBulkhead, that sends each
// request as BulkheadFilter does, through the bulkhead set holds under namer's name for the
// request, resolved with resilience.Get when the request is sent. A request whose name is empty,
// or whose policy Get refuses, fails with Get's error and is not sent. It returns a *ConfigError
// when set or namer is nil.
func BulkheadFilterBy(set *resilience.PolicySet, namer func(*http.Request) string) (Filter, error) {
	if set == nil {
		return nil, &ConfigError{Field: "PolicySet", Reason: "is nil"}
	}

	if namer == nil {
		return nil, &ConfigError{Field: "Namer", Reason: "is nil"}
	}

	return newBulkheadFilter("bulkhead", func(req *http.Request) (*resilience.Bulkhead, error) {
		p, err := resilience.Get[resilience.BulkheadConfig](set, namer(req))
		if err != nil {
			return nil, err
		}

		return asBulkhead(p)
	}), nil
}

// asBulkhead returns p as a bulkhead, and a *ConfigError when p is nil or of another kind.
func asBulkhead(p resilience.Policy) (*resilience.Bulkhead, error) {
	if p == nil {
		return nil, &ConfigError{Field: "Policy", Reason: "is nil"}
	}

	b, ok := p.(*resilience.Bulkhead)
	if !ok {
		return nil, &ConfigError{Field: "Policy", Reason: "is not a *resilience.Bulkhead"}
	}

	if b == nil {
		return nil, &ConfigError{Field: "Policy", Reason: "is nil"}
	}

	return b, nil
}

// newBulkheadFilter returns the bulkhead Filter called name, which holds a place in the bulkhead
// that bulkhead resolves for each request.
func newBulkheadFilter(name string, bulkhead bulkheadPolicy) Filter {
	return NewFilter(name, OrderBulkhead, func(next Transport) Transport {
		return TransportFunc(func(req *http.Request) (*http.Response, error) {
			b, err := bulkhead(req)
			if err != nil {
				closeRequestBody(req)

				return nil, err
			}

			release, err := b.Acquire(req.Context())
			if err != nil {
				closeRequestBody(req)

				return nil, err
			}

			resp, err := next.RoundTrip(req)
			if err != nil || resp == nil || resp.Body == nil {
				release()

				return resp, err
			}

			resp.Body = onClose(resp.Body, release)

			return resp, nil
		})
	})
}
