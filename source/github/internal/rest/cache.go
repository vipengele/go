package rest

import (
	"bytes"
	"context"
	"net/http"
	"strings"

	"go.vipengele.org/httpclient"
)

// A Cache holds the answers a client revalidates, each under the URL it was read from, query
// included.
//
// One cache belongs to one credential: an entry is per URL and holds whatever the token could see, so
// a client with another credential would be handed it. A Cache must be safe for concurrent use.
type Cache interface {
	// Get returns the entry of url. A cache that fails to load it returns false.
	Get(ctx context.Context, url string) (CachedResponse, bool)
	// Put replaces the entry of url. The call whose answer r is succeeds when Put fails.
	Put(ctx context.Context, url string, r CachedResponse) error
}

// A CachedResponse is what a Cache holds of an answer.
type CachedResponse struct {
	// ETag is the ETag of the answer. An entry with an empty one is not revalidated.
	ETag string
	// Link is the Link header of the answer, its values joined by commas.
	Link string
	// Body is the body of the answer. A client shares no slice with its callers or its Cache: it
	// copies the body it hands to Put and the one it takes from Get.
	Body []byte
}

// orderCache places cacheFilter after the credentials and outside the retry Filter, so that every
// attempt of a call carries the same If-None-Match.
const orderCache = (httpclient.OrderAuth + httpclient.OrderRetry) / 2

// cacheFilter makes a cacheable call conditional on the entry cache holds for its URL, and leaves in
// the call what remember and revalidated need. A request with an If-None-Match of its own manages its
// conditions itself, and the call is then not cacheable.
func cacheFilter(cache Cache) httpclient.Filter {
	return httpclient.NewFilter("github-cache", orderCache, func(next httpclient.Transport) httpclient.Transport {
		return httpclient.TransportFunc(func(req *http.Request) (*http.Response, error) {
			call := req.Context().Value(callKey{}).(*call)
			if _, own := req.Header["If-None-Match"]; own || !call.cacheable {
				return next.RoundTrip(req)
			}

			call.url = req.URL.String()

			if entry, ok := cache.Get(req.Context(), call.url); ok && entry.ETag != "" {
				call.cached = &entry
				req = req.Clone(req.Context())
				req.Header.Set("If-None-Match", entry.ETag)
			}

			return next.RoundTrip(req)
		})
	})
}

// cachedAnswer returns resp, the usable answer to call, with what the cache adds to it: a 304 to the
// entry becomes a 200 with its body, and a 200 with an ETag replaces the entry unless ctx has ended.
// A page of a paginated read that names no next page is never stored: a 304 to it says nothing of
// whether the list has grown past it.
func (c *Client) cachedAnswer(ctx context.Context, call *call, resp *Response) *Response {
	switch {
	case call.url == "":
	case resp.StatusCode == http.StatusNotModified && call.cached != nil:
		resp.StatusCode, resp.Body = http.StatusOK, bytes.Clone(call.cached.Body)

		// The pager reads the Link header, which a 304 may leave out, so a cached next relation is
		// restored.
		if len(resp.Header.Values("Link")) == 0 && hasNext([]string{call.cached.Link}) {
			resp.Header.Set("Link", call.cached.Link)
		}
	case resp.StatusCode == http.StatusOK && resp.Header.Get("ETag") != "" && ctx.Err() == nil &&
		(!call.paginated || hasNext(resp.Header.Values("Link"))):
		// A save that fails is a skipped write: the answer is whole without it.
		_ = c.cache.Put(ctx, call.url, CachedResponse{
			ETag: resp.Header.Get("ETag"),
			Link: strings.Join(resp.Header.Values("Link"), ", "),
			Body: bytes.Clone(resp.Body),
		})
	}

	return resp
}
