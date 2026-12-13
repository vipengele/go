package httpclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
)

// A terminal is the method that sends a Request: JSON, Text, Do or Response. Each sends the
// Request once, through the Client's chain, and leaves the Request unchanged.
//
// The response body of a status below 400 is capped at the Request's MaxResponseBytes: a
// Content-Length above the cap is refused before the body is read, and a body that turns out
// longer than the cap fails its read, in both cases with a *ResponseTooLargeError and with the
// body closed.
//
// JSON, Text and Do own the response: they read it and close its body. On a status of 400 or
// above each returns a status error, a *StatusError, keeping at most the Request's
// MaxResponseErrorBytes of the body; Response returns such a response as it is, with a nil error.
// An error from the chain comes back as it is, with nothing read.

// JSON sends the Request and decodes one JSON value from the response body into out, which
// json.Unmarshal would accept. The request carries the header Accept: application/json unless the
// Request or the Client's default headers set Accept. An empty body is an error wrapping io.EOF,
// and bytes after the first value are not read.
func (r *Request) JSON(ctx context.Context, out any) error {
	send := r
	if len(r.header.Values("Accept")) == 0 && len(r.client.header.Values("Accept")) == 0 {
		send = r.Header("Accept", "application/json")
	}

	resp, err := send.receive(ctx)
	if err != nil {
		return err
	}

	defer closeQuietly(resp.Body)

	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("httpclient: decode the response body: %w", err)
	}

	return nil
}

// Text sends the Request and returns the response body as a string.
func (r *Request) Text(ctx context.Context) (string, error) {
	resp, err := r.receive(ctx)
	if err != nil {
		return "", err
	}

	defer closeQuietly(resp.Body)

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("httpclient: read the response body: %w", err)
	}

	return string(data), nil
}

// Do sends the Request and discards the response body, which is read to its end so that the
// connection can be reused, and still capped.
func (r *Request) Do(ctx context.Context) error {
	resp, err := r.receive(ctx)
	if err != nil {
		return err
	}

	defer closeQuietly(resp.Body)

	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		return fmt.Errorf("httpclient: read the response body: %w", err)
	}

	return nil
}

// Response sends the Request and returns the response with its body unread. The caller reads and
// closes the body. The body of a status below 400 is capped, and its read fails with a
// *ResponseTooLargeError past the cap; a status of 400 or above is not an error, and its body is
// returned as the chain delivered it.
func (r *Request) Response(ctx context.Context) (*http.Response, error) {
	resp, _, err := r.send(ctx)
	if err != nil {
		return nil, err
	}

	if resp.Body == nil {
		resp.Body = http.NoBody
	}

	if resp.StatusCode >= http.StatusBadRequest {
		return resp, nil
	}

	return r.capped(resp)
}

// receive sends the Request and returns a response of a status below 400, with its body capped.
// A status of 400 or above becomes a *StatusError, and the body is closed.
func (r *Request) receive(ctx context.Context) (*http.Response, error) {
	resp, req, err := r.send(ctx)
	if err != nil {
		return nil, err
	}

	if resp.Body == nil {
		resp.Body = http.NoBody
	}

	if resp.StatusCode >= http.StatusBadRequest {
		return nil, r.statusError(req, resp)
	}

	return r.capped(resp)
}

// capped returns resp with its body capped at the Request's MaxResponseBytes, or closes the body
// and returns a *ResponseTooLargeError when the Content-Length is above the cap.
func (r *Request) capped(resp *http.Response) (*http.Response, error) {
	limit := r.maxResponseBytes
	if limit < 0 {
		return resp, nil
	}

	if resp.ContentLength > limit {
		closeQuietly(resp.Body)

		return nil, &ResponseTooLargeError{Limit: limit}
	}

	resp.Body = &cappedBody{body: resp.Body, limit: limit}

	return resp, nil
}

// statusError closes resp's body after reading at most the Request's MaxResponseErrorBytes of it,
// and returns the *StatusError that carries what was read. The method and the URL are req's, the
// request that was sent, with the URL cut to its scheme, host and path.
func (r *Request) statusError(req *http.Request, resp *http.Response) *StatusError {
	src := io.Reader(resp.Body)
	if r.maxResponseErrorBytes >= 0 {
		src = io.LimitReader(resp.Body, r.maxResponseErrorBytes)
	}

	// The status is the error being reported; a body that fails to read is kept as far as it read.
	data, _ := io.ReadAll(src)
	closeQuietly(resp.Body)

	redacted := &url.URL{Scheme: req.URL.Scheme, Host: req.URL.Host, Path: req.URL.Path, RawPath: req.URL.RawPath}

	carried := *resp
	carried.Body = io.NopCloser(bytes.NewReader(data))
	carried.ContentLength = int64(len(data))
	carried.Request = &http.Request{Method: req.Method, URL: redacted}

	return &StatusError{
		Method:     req.Method,
		StatusCode: resp.StatusCode,
		URL:        redirectLocation(req.URL),
		Response:   &carried,
	}
}

// A cappedBody is a response body that fails with a *ResponseTooLargeError once the body holds
// more than limit bytes. It yields at most limit bytes, and every read after the failure fails
// the same way.
type cappedBody struct {
	body  io.ReadCloser
	limit int64
	read  int64
	err   error
}

// Read reads from the body, failing once the body is found to exceed the limit.
func (c *cappedBody) Read(p []byte) (int, error) {
	if c.err != nil {
		return 0, c.err
	}

	// One byte past the limit is enough to tell that the body exceeds it.
	if remaining := c.limit + 1 - c.read; int64(len(p)) > remaining {
		p = p[:remaining]
	}

	n, err := c.body.Read(p)
	c.read += int64(n)

	if c.read > c.limit {
		c.err = &ResponseTooLargeError{Limit: c.limit}

		return n - int(c.read-c.limit), c.err
	}

	return n, err
}

// Close closes the body.
func (c *cappedBody) Close() error {
	return c.body.Close()
}

// closeQuietly closes a response body whose close error has nothing left to report.
func closeQuietly(body io.Closer) {
	_ = body.Close()
}
