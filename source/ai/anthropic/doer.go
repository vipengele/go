package anthropic

import (
	"context"
	"io"
	"net/http"

	"go.vipengele.org/httpclient"
)

// maxErrorBody is the most of a response body with status 400 or above that the SDK gets to read. The SDK
// reads such a body to its end, and httpclient.Client.RoundTrip applies none of its size caps to it.
const maxErrorBody = 64 << 10

// doer is the HTTP client the SDK sends through: every request goes to the httpclient.Client, never to
// http.DefaultClient. It marks each request idempotent, so the client's retry filter may repeat a POST. A
// Messages call has no side effect a repeat could duplicate, but a repeat after an ambiguous transport
// failure, where the request reached the provider and the response was lost, can bill the call twice. That is
// the price of retrying 429 and 529 safely; the application's retry policy decides which outcomes repeat.
//
// The mark goes into an httpclient.Attributes of the request's own. httpclient.WithAttributes returns a
// context that already carries one as it is, so marking the caller's set would make every later request
// sent with the caller's context idempotent, a POST with side effects included. The request therefore
// starts from an empty set: the client's filters neither see the attributes the caller's context carries nor
// write theirs back to it.
type doer struct {
	client *httpclient.Client
}

// Do sends req through the client's filters and engine.
func (d doer) Do(req *http.Request) (*http.Response, error) {
	ctx := httpclient.WithAttributes(withoutAttributes{req.Context()})
	httpclient.Idempotent().Set(httpclient.AttributesFrom(ctx), true)
	resp, err := d.client.RoundTrip(req.WithContext(ctx))
	if err == nil && resp.StatusCode >= http.StatusBadRequest {
		resp.Body = cappedBody{io.LimitReader(resp.Body, maxErrorBody), resp.Body}
	}
	return resp, err
}

// cappedBody reads through a limited reader and closes the body underneath it.
type cappedBody struct {
	io.Reader
	io.Closer
}

// withoutAttributes is its parent context with the httpclient.Attributes hidden: Value returns nil for the
// key under which the parent carries them, and everything else (cancellation, deadline, other values)
// comes from the parent.
type withoutAttributes struct {
	context.Context
}

func (c withoutAttributes) Value(key any) any {
	v := c.Context.Value(key)
	if _, ok := v.(*httpclient.Attributes); ok {
		return nil
	}
	return v
}
