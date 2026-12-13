package httpclient

import "net/http"

// A Transport takes one request and returns one response. An Engine is the innermost Transport,
// and every Filter is a Transport that holds another. The method set is that of
// http.RoundTripper, so an http.RoundTripper is a Transport with no adapter.
//
// An implementation meets three obligations, whatever http.RoundTripper says about itself:
//
//   - It honours the cancellation of the request's context: ending the context ends the request,
//     including a response body still being read.
//   - The caller closes the response body, and the implementation does not close it on the
//     caller's behalf. A connection is reused only after the body is read and closed.
//   - It does not modify the request, except to consume and close its body. An implementation
//     that needs a different request sends a clone of it.
//
// RoundTrip returns a nil response with a non-nil error, and a non-nil response with a nil error.
type Transport interface {
	RoundTrip(*http.Request) (*http.Response, error)
}

// TransportFunc is a function used as a Transport. It meets the Transport obligations only as far
// as the function does.
type TransportFunc func(*http.Request) (*http.Response, error)

// RoundTrip calls f(req).
func (f TransportFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}
