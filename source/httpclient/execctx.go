package httpclient

import (
	"net/http"
	"slices"

	"go.vipengele.org/commons/execctx"
)

// executionContextFilterName is the name of the Filter that New installs to send the execution
// context.
const executionContextFilterName = "execution-context"

// executionContextHeaders returns the headers the execution-context Filter owns on every request.
func executionContextHeaders() []string {
	return []string{execctx.CorrelationIDHeader, execctx.UpstreamIDHeader, execctx.UpstreamServiceHeader}
}

// executionContextFilter returns the Filter that sends the request context's Correlation ID in the
// X-Correlation-Id header, the ID of its execution context node in X-Upstream-Id and the node's
// service name in X-Upstream-Service, each replacing what the caller set under any key that
// canonicalises to it. A header the context has no value for is not sent, whatever the caller set,
// an empty value included: a node with no Correlation ID or no service name still sends the other
// headers. The Filter sits outside the retry Filter, so every attempt carries the same values, and
// sends the request on as a clone unless it has nothing to set and nothing to remove.
func executionContextFilter() Filter {
	return NewFilter(executionContextFilterName, OrderExecutionContext, func(next Transport) Transport {
		return TransportFunc(func(req *http.Request) (*http.Response, error) {
			ctx := req.Context()
			correlationID, id, name := execctx.CorrelationID(ctx), execctx.ID(ctx), execctx.ServiceName(ctx)

			if correlationID == "" && id == "" && name == "" && !hasHeader(req.Header, executionContextHeaders()) {
				return next.RoundTrip(req)
			}

			out := req.Clone(ctx)
			// Clone copies Trailer, and the body sets the trailer values at its end on req's map, so
			// the clone shares that map for them to be sent.
			out.Trailer = req.Trailer

			if out.Header == nil {
				out.Header = http.Header{}
			}

			deleteHeaders(out.Header, executionContextHeaders())

			if correlationID != "" {
				out.Header.Set(execctx.CorrelationIDHeader, correlationID)
			}

			if id != "" {
				out.Header.Set(execctx.UpstreamIDHeader, id)
			}

			if name != "" {
				out.Header.Set(execctx.UpstreamServiceHeader, name)
			}

			return next.RoundTrip(out)
		})
	})
}

// hasHeader reports whether h holds a key whose canonical form is one of names, whatever its
// values. net/http sends a key as it is stored and an empty value as an empty field, and the
// server reads either under the canonical form.
func hasHeader(h http.Header, names []string) bool {
	for key := range h {
		if slices.Contains(names, http.CanonicalHeaderKey(key)) {
			return true
		}
	}

	return false
}
