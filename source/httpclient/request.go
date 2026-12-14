package httpclient

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
)

// A Request describes one HTTP request a Client sends. It is built by the Client's Get, Post, Put,
// Patch, Delete and Request methods and refined by its own methods, each of which returns a new
// Request and leaves the one it is called on unchanged. Sending a Request changes nothing in it,
// so one Request can be sent again, and from several goroutines at once.
//
// Nothing is sent, and nothing about the URL or the body is checked, until the Request is sent.
type Request struct {
	client *Client
	method string
	rawURL string
	header http.Header
	query  *queryNode
	// queryMemo holds the encoding of query. Query gives each new head a fresh one and the other
	// builders copy the pointer, so the encodings live once per query state and the nodes behind
	// the head hold none. It is nil while query is.
	queryMemo *encodedQuery
	body      *requestBody
	attrs     []func(*Attributes)

	// maxResponseBytes and maxResponseErrorBytes are the resolved caps on the response body and
	// on the part of an error response body that is kept; unlimited is no cap.
	maxResponseBytes      int64
	maxResponseErrorBytes int64
}

// queryNode is one query parameter added to a Request, linked to the parameters added before it.
// A node is never changed once built, so Requests branched from one another share their common
// nodes.
type queryNode struct {
	prev       *queryNode
	key, value string
}

// encodedQuery holds the encoding of the list ending at a Request's query head, computed by the first send that
// needs it and shared by every later send, whichever goroutine makes it.
type encodedQuery struct {
	once    sync.Once
	encoded string
}

// encodedQuery returns the encoded query parameters of r, empty when it has none.
func (r *Request) encodedQuery() string {
	if r.queryMemo == nil {
		return ""
	}

	r.queryMemo.once.Do(func() {
		r.queryMemo.encoded = r.query.values().Encode()
	})

	return r.queryMemo.encoded
}

// values returns the parameters of the list ending at n, in the order they were added.
func (n *queryNode) values() url.Values {
	var nodes []*queryNode

	for ; n != nil; n = n.prev {
		nodes = append(nodes, n)
	}

	if len(nodes) == 0 {
		return nil
	}

	out := make(url.Values)

	for _, node := range slices.Backward(nodes) {
		out.Add(node.key, node.value)
	}

	return out
}

// Get returns a GET Request for rawURL.
func (c *Client) Get(rawURL string) *Request {
	return c.Request(http.MethodGet, rawURL)
}

// Post returns a POST Request for rawURL.
func (c *Client) Post(rawURL string) *Request {
	return c.Request(http.MethodPost, rawURL)
}

// Put returns a PUT Request for rawURL.
func (c *Client) Put(rawURL string) *Request {
	return c.Request(http.MethodPut, rawURL)
}

// Patch returns a PATCH Request for rawURL.
func (c *Client) Patch(rawURL string) *Request {
	return c.Request(http.MethodPatch, rawURL)
}

// Delete returns a DELETE Request for rawURL.
func (c *Client) Delete(rawURL string) *Request {
	return c.Request(http.MethodDelete, rawURL)
}

// Request returns a Request with the given method for rawURL.
//
// With a base URL, rawURL is either a path or an absolute URL. A path is appended to the base
// URL's path, whatever slashes either carries, keeps any query it holds, and is refused when one
// of its segments is "." or "..", which would climb out of the base. An absolute URL is accepted
// only when its scheme is the base URL's and it names the same authority: the same hostname on
// the same effective port. Without a base URL, rawURL is an absolute http or https URL. A URL
// that names a host but no scheme, such as //other.example/x, is always refused. A refused URL is
// reported, as a *ConfigError for the field "URL", when the Request is sent.
func (c *Client) Request(method, rawURL string) *Request {
	return &Request{
		client:                c,
		method:                method,
		rawURL:                rawURL,
		maxResponseBytes:      c.maxResponseBytes,
		maxResponseErrorBytes: c.maxResponseErrorBytes,
	}
}

// Header returns a Request that sends the header key with value, replacing any value of key the
// Request or the Client's default headers hold.
//
// A Host header is refused: the URL's authority decides where the request goes, so sending the
// Request returns a *ConfigError for "Header" and sends nothing.
func (r *Request) Header(key, value string) *Request {
	next := *r
	next.header = r.header.Clone()

	if next.header == nil {
		next.header = http.Header{}
	}

	next.header.Set(key, value)

	return &next
}

// Query returns a Request that adds the query parameter key with value. The parameters added this
// way are encoded and appended to any query the URL already holds.
func (r *Request) Query(key, value string) *Request {
	next := *r
	next.query = &queryNode{prev: r.query, key: key, value: value}
	next.queryMemo = new(encodedQuery)

	return &next
}

// BodyJSON returns a Request whose body is v encoded as JSON. v is encoded at each send, and the
// attempts of one send replay the same bytes. The body sets the Content-Type application/json
// unless the Request has a Content-Type header. An error encoding v is returned by the send,
// wrapped, before anything is sent.
func (r *Request) BodyJSON(v any) *Request {
	next := *r
	next.body = jsonBody(v)

	return &next
}

// BodyBytes returns a Request whose body is a copy of b, taken now, with the Content-Type
// contentType unless it is empty or the Request has a Content-Type header.
func (r *Request) BodyBytes(b []byte, contentType string) *Request {
	next := *r
	next.body = bytesBody(bytes.Clone(b), contentType)

	return &next
}

// Body returns a Request whose body is read from what open returns, with the Content-Type
// contentType unless it is empty or the Request has a Content-Type header. open is called for the
// first attempt of each send and again for each attempt that replays the body, so each call
// returns a new reader of the same content. An error from open on the first attempt is returned
// by the send, wrapped; a nil open is refused by the send with a *ConfigError for "Body".
func (r *Request) Body(open func() (io.ReadCloser, error), contentType string) *Request {
	next := *r
	next.body = funcBody(open, contentType)

	return &next
}

// Attr returns a Request that calls fn, at each send, with the Attributes of the request's
// context, before the request enters the chain. The functions run in the order they were added.
func (r *Request) Attr(fn func(*Attributes)) *Request {
	next := *r
	next.attrs = append(slices.Clip(r.attrs), fn)

	return &next
}

// MaxResponseBytes returns a Request whose response body is capped at n bytes, overriding the
// Client's cap: 0 selects the default of 10 MiB and a negative n removes the cap.
func (r *Request) MaxResponseBytes(n int64) *Request {
	next := *r
	next.maxResponseBytes = resolveCap(n, defaultMaxResponseBytes)

	return &next
}

// MaxResponseErrorBytes returns a Request that keeps at most n bytes of an error response body,
// overriding the Client's cap: 0 selects the default of 64 KiB and a negative n removes the cap.
func (r *Request) MaxResponseErrorBytes(n int64) *Request {
	next := *r
	next.maxResponseErrorBytes = resolveCap(n, defaultMaxResponseErrorBytes)

	return &next
}

// hostRefused is the error for a Host header, which the URL's authority decides.
func hostRefused() error {
	return &ConfigError{Field: "Header", Reason: "sets Host, which the URL's authority decides"}
}

// requestBaseURLKey is the context key of the base URL of the Client sending a request, a nil
// *url.URL when it has none. Unlike the BaseURL attribute, it lives in the request's own context
// and is a copy distinct from the attribute's, so no other Client and no Attr function can change
// it.
type requestBaseURLKey struct{}

// send builds one *http.Request from r and sends it through the Client's chain.
//
// The request's context is WithAttributes(ctx): when ctx already carries Attributes, the Attr
// functions write into those, and a caller reads them back from ctx. Its headers are the Client's
// default headers, then the body's Content-Type, then the Request's own headers, each replacing
// the one before under the same name. The request's context carries a copy of its own Client's
// base URL, a nil one when the Client has none, and the auth Filter binds its origin from that value
// alone; the BaseURL entry in the Attributes is another copy, so editing it changes neither.
// The BaseURL entry in the Attributes is set before the Attr functions run, so an Attr of the same
// name overrides it there; Attributes shared across Clients sending at once can hold another
// Client's value, which is why nothing that sends a credential reads it. A Host header among them
// is refused with a *ConfigError
// for "Header": a Host other than the URL's authority could carry the request, and its
// credentials, to another origin through a forward proxy, which addresses it by Host.
//
// send returns the response and the *http.Request it sent with a nil error, or the error with a
// nil response. The *http.Request is non-nil whenever the request was built, also when the chain
// returns an error, so a caller can name its method and its URL; it is nil when the URL, a header,
// the body or the method is refused, and then nothing is sent. The *http.Request belongs to the chain once
// sent: a caller reads its Method and URL and changes nothing in it. Its URL can carry a
// credential in its userinfo or query, so a caller quoting it in an error uses redirectLocation.
func (r *Request) send(ctx context.Context) (*http.Response, *http.Request, error) {
	if ctx == nil {
		return nil, nil, errors.New("httpclient: nil Context")
	}

	u, err := resolveURL(r.client.baseURL, r.rawURL, r.encodedQuery())
	if err != nil {
		return nil, nil, err
	}

	if _, ok := r.client.header["Host"]; ok {
		return nil, nil, hostRefused()
	}

	if _, ok := r.header["Host"]; ok {
		return nil, nil, hostRefused()
	}

	var base *url.URL
	if r.client.baseURL != nil {
		b := *r.client.baseURL
		base = &b
	}

	// The context holds a copy of its own: an Attr function that reads BaseURL and edits that URL in
	// place changes the attribute's copy, never the one the auth Filter binds.
	var bound *url.URL
	if base != nil {
		b := *base
		bound = &b
	}

	ctx = context.WithValue(WithAttributes(ctx), requestBaseURLKey{}, bound)

	req, err := http.NewRequestWithContext(ctx, r.method, u.String(), nil)
	if err != nil {
		return nil, nil, fmt.Errorf("httpclient: build the request: %w", err)
	}

	req.Header = r.client.header.Clone()
	if req.Header == nil {
		req.Header = http.Header{}
	}

	if r.body != nil {
		getBody, length, err := r.body.prepare()
		if err != nil {
			return nil, nil, err
		}

		rc, err := getBody()
		if err != nil {
			return nil, nil, fmt.Errorf("httpclient: open the request body: %w", err)
		}

		req.Body = rc
		req.GetBody = getBody
		req.ContentLength = length

		if r.body.contentType != "" {
			req.Header.Set("Content-Type", r.body.contentType)
		}
	}

	for key, values := range r.header {
		req.Header[key] = slices.Clone(values)
	}

	attrs := AttributesFrom(ctx)

	baseURLKey().Set(attrs, base)

	for _, fn := range r.attrs {
		fn(attrs)
	}

	resp, err := r.client.transport.RoundTrip(req)
	if err != nil {
		return nil, req, err
	}

	return resp, req, nil
}

// resolveURL returns the URL rawURL names against base, a nil base meaning none, with the encoded
// query appended to its own query. It returns a *ConfigError for the field "URL" when rawURL is refused.
func resolveURL(base *url.URL, rawURL string, query string) (*url.URL, error) {
	refuse := func(reason string) error {
		return &ConfigError{Field: "URL", Reason: reason}
	}

	if strings.HasPrefix(rawURL, "//") {
		return nil, refuse("names a host without a scheme")
	}

	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, refuse("is not a valid URL")
	}

	var out *url.URL

	switch {
	case u.Scheme != "":
		if u.Scheme != "http" && u.Scheme != "https" {
			return nil, refuse(fmt.Sprintf("scheme %q is not http or https", u.Scheme))
		}

		if u.Hostname() == "" {
			return nil, refuse("has no host")
		}

		if base != nil && (!strings.EqualFold(u.Scheme, base.Scheme) || !sameAuthority(base, u)) {
			return nil, refuse("is not on the scheme and authority of the base URL")
		}

		out = u
	case u.Host != "":
		return nil, refuse("names a host without a scheme")
	case base == nil:
		return nil, refuse("is relative and the client has no base URL")
	default:
		for segment := range strings.SplitSeq(u.Path, "/") {
			if segment == "." || segment == ".." {
				return nil, refuse(fmt.Sprintf("path segment %q leaves the base URL", segment))
			}
		}

		escaped := strings.TrimRight(base.EscapedPath(), "/") + "/" + strings.TrimLeft(u.EscapedPath(), "/")

		path, err := url.PathUnescape(escaped)
		if err != nil {
			return nil, refuse("has an invalid path escape")
		}

		out = &url.URL{
			Scheme:   base.Scheme,
			Host:     base.Host,
			Path:     path,
			RawPath:  escaped,
			RawQuery: u.RawQuery,
		}
	}

	if query != "" {
		if out.RawQuery != "" {
			out.RawQuery += "&"
		}

		out.RawQuery += query
	}

	return out, nil
}
