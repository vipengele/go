package httpclient

import (
	"net/http"

	"go.vipengele.org/commons/execctx"
)

// executionContextFilterName is the name of the Filter that New installs to send the execution
// context.
const executionContextFilterName = "execution-context"

// executionContextFilter returns the Filter that sends the ID of the request context's execution
// context node in the X-Correlation-Id header and its service name in X-Service-Name, each
// replacing a value the caller set. A request whose context holds no node, or a node with no
// service name, carries no header for what is missing, a value the caller set being removed.
// The Filter sits outside the retry Filter, so every attempt carries the same ID, and sends the
// request on as a clone.
func executionContextFilter() Filter {
	return NewFilter(executionContextFilterName, OrderExecutionContext, func(next Transport) Transport {
		return TransportFunc(func(req *http.Request) (*http.Response, error) {
			ctx := req.Context()
			id, name := execctx.ID(ctx), execctx.ServiceName(ctx)

			if id == "" && name == "" && req.Header.Get(execctx.IDHeader) == "" &&
				req.Header.Get(execctx.ServiceNameHeader) == "" {
				return next.RoundTrip(req)
			}

			out := req.Clone(ctx)
			// Clone copies Trailer, and the body sets the trailer values at its end on req's map, so
			// the clone shares that map for them to be sent.
			out.Trailer = req.Trailer
			setOrDelete(out.Header, execctx.IDHeader, id)
			setOrDelete(out.Header, execctx.ServiceNameHeader, name)

			return next.RoundTrip(out)
		})
	})
}

// setOrDelete sets the header to value, or removes it when value is empty.
func setOrDelete(h http.Header, key, value string) {
	if value == "" {
		h.Del(key)

		return
	}

	h.Set(key, value)
}
