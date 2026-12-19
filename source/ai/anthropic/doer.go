package anthropic

import (
	"context"
	"net/http"

	"go.vipengele.org/httpclient"
)

// doer is the HTTP client the SDK sends through: every request goes to the httpclient.Client, never to
// http.DefaultClient. It marks each request idempotent, since a Messages call has no side effect a repeat
// could duplicate, so the client's retry filter may repeat a POST.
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
	return d.client.RoundTrip(req.WithContext(ctx))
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
