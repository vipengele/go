package anthropic

import (
	"net/http"

	"go.vipengele.org/httpclient"
)

// doer is the HTTP client the SDK sends through: every request goes to the httpclient.Client, never to
// http.DefaultClient. It marks each request idempotent, since a Messages call has no side effect a repeat
// could duplicate, so the client's retry filter may repeat a POST.
type doer struct {
	client *httpclient.Client
}

// Do sends req through the client's filters and engine.
func (d doer) Do(req *http.Request) (*http.Response, error) {
	ctx := httpclient.WithAttributes(req.Context())
	httpclient.Idempotent().Set(httpclient.AttributesFrom(ctx), true)
	return d.client.RoundTrip(req.WithContext(ctx))
}
