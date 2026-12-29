package rest

import (
	"context"
	"fmt"
	"io"
	"net/http"

	"go.vipengele.org/httpclient"
)

// maxDrainBytes is how much of the body of a web page is read so that its connection is used again.
const maxDrainBytes = 64 << 10

// A web asks for web pages. Its chain holds no credential, cache or retry Filter.
type web struct {
	http      *httpclient.Client
	url       string
	userAgent string
}

func newWeb(userAgent string, o options, timeout httpclient.Filter) (*web, error) {
	opts := []httpclient.Option{
		httpclient.WithBaseURL(o.webURL),
		httpclient.WithEngine(newPageEngine(o.httpClient)),
		httpclient.WithFilter(timeout),
	}
	if o.logger != nil {
		opts = append(opts, httpclient.WithLogger(o.logger))
	}

	c, err := httpclient.New(opts...)
	if err != nil {
		return nil, err
	}

	return &web{http: c, url: o.webURL, userAgent: userAgent}, nil
}

// newPageEngine returns the Transport of the web pages, which follows no redirect. It sends through a
// copy of client, when that is not nil, without its Jar: a cookie is a credential.
func newPageEngine(client *http.Client) httpclient.Transport {
	noFollow := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if client == nil {
		return httpclient.NewEngineWithRedirects(noFollow)
	}

	own := *client
	own.CheckRedirect = noFollow
	own.Jar = nil

	return httpclient.NewClientEngine(&own)
}

// Page sends one GET for the web page at path, an escaped path below the web URL, and returns the
// answer whatever its status, its body closed. It sends no credential, follows no redirect, is not
// cached and is not sent again.
func (c *Client) Page(ctx context.Context, path string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.web.url+path, nil)
	if err != nil {
		return nil, fmt.Errorf("github: GET %s: %w", path, err)
	}

	req.Header.Set("User-Agent", c.web.userAgent)

	resp, err := c.web.http.RoundTrip(req)
	if err != nil {
		return nil, fmt.Errorf("github: GET %s: %w", path, err)
	}

	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxDrainBytes))
	_ = resp.Body.Close()

	return resp, nil
}
