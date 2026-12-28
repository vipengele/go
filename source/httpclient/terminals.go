package httpclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

// JSON sends the Request and decodes one JSON value from the response body into out, which
// json.Unmarshal would accept. The request carries the header Accept: application/json unless the
// Request or the Client's default headers set Accept. An empty body is an error wrapping io.EOF.
// Bytes after the first value are not decoded or checked: the terminal closes the body without
// reading the rest, though the default Engine's transport may read and discard a bounded remainder
// on close to reuse the connection. A 101 Switching Protocols response is refused with an error and
// its body closed unread. The Client sets no deadline: the deadline of ctx bounds the exchange,
// the body read included, except over an HTTP/2 connection whose writer is stalled (see Deadlines
// in the package documentation).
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

	// The decoder returns a read error as its reader returned it, so redacting at the reader
	// leaves the decoder's own errors, a *json.UnmarshalTypeError naming a field of out or an
	// UnmarshalJSON error, unredacted and reachable by errors.As whatever their text.
	if err := json.NewDecoder(redactingReader{r: resp.Body}).Decode(out); err != nil {
		return fmt.Errorf("httpclient: decode the response body: %w", err)
	}

	return nil
}

// A redactingReader reads from r and passes each read error through redactBodyError.
type redactingReader struct {
	r io.Reader
}

// Read reads from the underlying reader, redacting its error.
func (r redactingReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)

	return n, redactBodyError(err)
}

// Text sends the Request and returns the response body as a string. A 101 Switching Protocols
// response is refused with an error and its body closed unread. The Client sets no deadline: the
// deadline of ctx bounds the exchange, the body read included, except over an HTTP/2 connection
// whose writer is stalled (see Deadlines in the package documentation).
func (r *Request) Text(ctx context.Context) (string, error) {
	resp, err := r.receive(ctx)
	if err != nil {
		return "", err
	}

	defer closeQuietly(resp.Body)

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("httpclient: read the response body: %w", redactBodyError(err))
	}

	return string(data), nil
}

// Do sends the Request and discards the response body, which is read to its end so that the
// connection can be reused, and still capped. A 101 Switching Protocols response is refused with an
// error and its body closed unread. The Client sets no deadline: the deadline of ctx bounds the
// exchange, the body read included, except over an HTTP/2 connection whose writer is stalled (see
// Deadlines in the package documentation).
func (r *Request) Do(ctx context.Context) error {
	resp, err := r.receive(ctx)
	if err != nil {
		return err
	}

	defer closeQuietly(resp.Body)

	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		return fmt.Errorf("httpclient: read the response body: %w", redactBodyError(err))
	}

	return nil
}

// Response sends the Request and returns the response with its body unread. The caller reads and
// closes the body. The body is capped at MaxResponseBytes, and its read fails with a
// *ResponseTooLargeError past the cap. Below 400, a Content-Length above the cap is refused with a
// *ResponseTooLargeError before the body is read, except for a response that carries no body (to a
// HEAD request, or of status 204 or 304), whose Content-Length describes a representation that is
// not sent. A status of 400 or above is not an error: its
// response is returned whatever its Content-Length, with the body streaming under the cap. The
// Client sets no deadline: the deadline of ctx bounds the exchange, and reads of the returned body
// too, except over an HTTP/2 connection whose writer is stalled (see Deadlines in the package
// documentation), so a caller reading it passes a context with one. A 101 Switching Protocols response is
// returned, its body the upgraded connection with its write side kept: Write and CloseWrite are
// present only when the Engine's body has them. A client with a nonzero Timeout hides them, since
// net/http wraps every body in a timer body that exposes only Read and Close, and its Timeout no
// longer bounds reads of the upgraded connection, so a caller who upgrades uses a client without
// Timeout and bounds the exchange with ctx. net/http stops watching ctx once it hands the
// connection over, so Response closes the upgraded connection when ctx ends: a read blocked on a
// silent peer then fails. Over TLS, closing first sends a close_notify alert, and when the peer has
// stopped reading and the send buffer is full the alert can delay the close, and so the failure of
// a blocked read, by up to the 5 seconds crypto/tls allows. Closing the body first releases that
// watch.
func (r *Request) Response(ctx context.Context) (*http.Response, error) {
	resp, req, err := r.send(ctx)
	if err != nil {
		return nil, err
	}

	if resp.Body == nil {
		resp.Body = http.NoBody
	}

	if resp.StatusCode >= http.StatusBadRequest {
		if r.maxResponseBytes != unlimited {
			resp.Body = capBody(resp.Body, r.maxResponseBytes)
		}

		return resp, nil
	}

	resp, err = r.capped(req, resp)
	if err != nil {
		return nil, err
	}

	if resp.StatusCode == http.StatusSwitchingProtocols {
		resp.Body = closeWhenDone(ctx, resp.Body)
	}

	return resp, nil
}

// receive sends the Request and returns a response of a status below 400, with its body capped.
// A status of 400 or above becomes a *StatusError, and the body is closed. A 101 Switching
// Protocols is refused and its body closed: net/http hands back the upgraded connection as the
// body, whose reads the request context no longer bounds, so reading it could block past the
// caller's deadline on a silent peer.
func (r *Request) receive(ctx context.Context) (*http.Response, error) {
	resp, req, err := r.send(ctx)
	if err != nil {
		return nil, err
	}

	if resp.Body == nil {
		resp.Body = http.NoBody
	}

	if resp.StatusCode == http.StatusSwitchingProtocols {
		closeQuietly(resp.Body)

		return nil, errors.New("httpclient: the response switched protocols")
	}

	if resp.StatusCode >= http.StatusBadRequest {
		return nil, r.statusError(req, resp)
	}

	return r.capped(req, resp)
}

// capped returns resp with its body capped at the Request's MaxResponseBytes, or closes the body
// and returns a *ResponseTooLargeError when the Content-Length is above the cap. A response that
// carries no body, to a HEAD request or of status 204 or 304, is exempt from the Content-Length
// refusal, since its Content-Length describes the representation a GET would return. The cap
// bounds the bytes delivered to the caller, not those the transport reads on close.
func (r *Request) capped(req *http.Request, resp *http.Response) (*http.Response, error) {
	limit := r.maxResponseBytes
	if limit == unlimited {
		return resp, nil
	}

	if resp.ContentLength > limit && !bodyless(req, resp) {
		closeQuietly(resp.Body)

		return nil, &ResponseTooLargeError{Limit: limit}
	}

	resp.Body = capBody(resp.Body, limit)

	return resp, nil
}

// statusError closes resp's body after reading at most the Request's MaxResponseErrorBytes of it,
// and returns the *StatusError that carries what was read. The method and the URL are req's, the
// request that was sent.
//
// A Content-Length above the cap already shows the body is longer, so exactly the cap is read and
// the body is truncated once that much arrives: net/http frames the body it exposes to a known
// Content-Length (it reports -1 when it decompresses transparently), so a read past the cap would
// wait on a peer that stalls after the cap's bytes. Otherwise, with the length unknown or at most
// the cap, the body is read one byte past the cap, so that a body longer than the cap is reported
// as truncated rather than mistaken for one of exactly the cap; the extra byte is not kept. The
// answer to a HEAD request has no body, so none is read and its Content-Length, which describes the
// representation a GET would return, is carried as the upstream sent it.
//
// The status is the error being reported, so a body that fails to read is kept as far as it read
// and its read error, redacted like the owning terminals', is carried as BodyErr.
func (r *Request) statusError(req *http.Request, resp *http.Response) *StatusError {
	head := req.Method == http.MethodHead
	limit := r.maxResponseErrorBytes

	var (
		data      []byte
		truncated bool
		bodyErr   error
	)

	if !head {
		capped := limit != unlimited && limit < math.MaxInt64
		known := capped && resp.ContentLength > limit

		src := io.Reader(resp.Body)

		switch {
		case known:
			src = io.LimitReader(resp.Body, limit)
		case capped:
			src = io.LimitReader(resp.Body, limit+1)
		}

		var err error

		data, err = io.ReadAll(src)
		if err != nil {
			bodyErr = redactBodyError(err)
		}

		switch {
		case known && int64(len(data)) == limit:
			truncated = true
		case limit != unlimited && int64(len(data)) > limit:
			data = data[:limit]
			truncated = true
		}
	}

	closeQuietly(resp.Body)

	carried := *resp
	carried.Body = io.NopCloser(bytes.NewReader(data))
	carried.TransferEncoding = nil
	carried.Header = resp.Header.Clone()
	if carried.Header == nil {
		carried.Header = http.Header{}
	}
	if !head {
		carried.ContentLength = int64(len(data))
		carried.Header.Set("Content-Length", strconv.Itoa(len(data)))
	}
	carried.Header.Del("Transfer-Encoding")
	carried.Request = &http.Request{Method: req.Method, URL: req.URL}

	return &StatusError{
		Method:     req.Method,
		StatusCode: resp.StatusCode,
		URL:        req.URL.String(),
		Response:   &carried,
		Truncated:  truncated,
		BodyErr:    bodyErr,
	}
}

// bodyless reports whether resp, the answer to req, carries no body whatever its Content-Length.
func bodyless(req *http.Request, resp *http.Response) bool {
	return (req != nil && req.Method == http.MethodHead) ||
		resp.StatusCode == http.StatusNoContent ||
		resp.StatusCode == http.StatusNotModified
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

// A cappedReadWriteBody is a cappedBody over a body that is also an io.Writer, such as the
// io.ReadWriteCloser of a 101 Switching Protocols response. The cap applies to reads only; Write
// passes through to the original body unchanged.
type cappedReadWriteBody struct {
	*cappedBody
	writer io.Writer
}

// Write writes to the original body.
func (c *cappedReadWriteBody) Write(p []byte) (int, error) {
	return c.writer.Write(p)
}

// A closeWriter shuts down the write side of a connection, leaving its read side open. The body of
// a 101 Switching Protocols response from net/http is one.
type closeWriter interface {
	CloseWrite() error
}

// A cappedHalfCloseBody is a cappedReadWriteBody over a body that can also half-close.
type cappedHalfCloseBody struct {
	*cappedReadWriteBody
	closeWriter closeWriter
}

// CloseWrite shuts down the write side of the original body.
func (c *cappedHalfCloseBody) CloseWrite() error {
	return c.closeWriter.CloseWrite()
}

// capBody caps body at limit bytes. A body that implements io.Writer keeps its write side in the
// result, so that a caller asserting io.ReadWriteCloser still succeeds, and a body that also
// implements CloseWrite keeps it, so that a caller can half-close the connection.
func capBody(body io.ReadCloser, limit int64) io.ReadCloser {
	capped := &cappedBody{body: body, limit: limit}

	w, ok := body.(io.Writer)
	if !ok {
		return capped
	}

	rw := &cappedReadWriteBody{cappedBody: capped, writer: w}

	if cw, ok := body.(closeWriter); ok {
		return &cappedHalfCloseBody{cappedReadWriteBody: rw, closeWriter: cw}
	}

	return rw
}

// Read reads from the body, failing once the body is found to exceed the limit.
func (c *cappedBody) Read(p []byte) (int, error) {
	if c.err != nil {
		return 0, c.err
	}

	// One byte past the limit is enough to tell that the body exceeds it. remaining+1 is computed
	// only when remaining is below len(p), so it cannot overflow under a limit of math.MaxInt64.
	if remaining := c.limit - c.read; remaining < int64(len(p)) {
		p = p[:remaining+1]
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

// An upgradedBody is the body of a 101 Switching Protocols response, closed when its context ends.
// net/http stops watching the request context once it hands the connection over, so without the
// close a read on a silent peer blocks past the caller's deadline. The body is closed once, by
// whichever of Close and the end of the context comes first; Close returns the error of that close.
// Over TLS the close first sends a close_notify alert, which a peer that has stopped reading and a
// full send buffer can delay by up to the 5 seconds crypto/tls allows, and the failure of a blocked
// read with it.
type upgradedBody struct {
	ctx  context.Context
	body io.ReadCloser
	stop func() bool
	once sync.Once
	err  error
}

// Read reads from the body. An io.EOF met once the context has ended is returned as the context's
// error: over TLS the peer can answer the close_notify of the context's close before the connection
// is closed, and the io.EOF that ends the read then says nothing of the stream being complete.
func (u *upgradedBody) Read(p []byte) (int, error) {
	n, err := u.body.Read(p)
	if errors.Is(err, io.EOF) && u.ctx.Err() != nil {
		err = u.ctx.Err()
	}

	return n, err
}

// Close stops watching the context and closes the body.
func (u *upgradedBody) Close() error {
	u.stop()

	return u.close()
}

// close closes the body the first time it is called and returns the error of that close.
func (u *upgradedBody) close() error {
	u.once.Do(func() { u.err = u.body.Close() })

	return u.err
}

// An upgradedReadWriteBody is an upgradedBody over a body that is also an io.Writer.
type upgradedReadWriteBody struct {
	*upgradedBody
	writer io.Writer
}

// Write writes to the body.
func (u *upgradedReadWriteBody) Write(p []byte) (int, error) {
	return u.writer.Write(p)
}

// An upgradedHalfCloseBody is an upgradedReadWriteBody over a body that can also half-close.
type upgradedHalfCloseBody struct {
	*upgradedReadWriteBody
	closeWriter closeWriter
}

// CloseWrite shuts down the write side of the body.
func (u *upgradedHalfCloseBody) CloseWrite() error {
	return u.closeWriter.CloseWrite()
}

// closeWhenDone returns body as an upgradedBody closed when ctx ends, keeping the Write and
// CloseWrite methods body implements.
func closeWhenDone(ctx context.Context, body io.ReadCloser) io.ReadCloser {
	u := &upgradedBody{ctx: ctx, body: body}
	u.stop = context.AfterFunc(ctx, func() { _ = u.close() })

	w, ok := body.(io.Writer)
	if !ok {
		return u
	}

	rw := &upgradedReadWriteBody{upgradedBody: u, writer: w}

	if cw, ok := body.(closeWriter); ok {
		return &upgradedHalfCloseBody{upgradedReadWriteBody: rw, closeWriter: cw}
	}

	return rw
}

// redactBodyError returns err, or a fixed error when err's text quotes what the server sent.
// net/http reports a malformed response trailer from the body read, after Engine.RoundTrip has
// returned, in an error that quotes it: the malformed MIME line over HTTP/1, and over HTTP/2 the
// name of an invalid trailer field or of an unknown pseudo-header, which a stream error carries in
// its text. Its HTTP/2 transport ends a body the server cuts off with a GOAWAY in an error quoting
// the frame's debug data. The text is checked before anything else, since net/http's client
// timeout wraps a read error in one that matches context.DeadlineExceeded and keeps its text; a
// fixed error replacing one that matches context.DeadlineExceeded or context.Canceled wraps that
// sentinel. Other context errors, io.EOF, io.ErrUnexpectedEOF and a *ResponseTooLargeError are
// returned as they are.
func redactBodyError(err error) error {
	if err == nil {
		return nil
	}

	var fixed string

	switch text := err.Error(); {
	case strings.Contains(text, "malformed MIME header"), quotesHTTP2Field(text):
		fixed = "httpclient: the response carried a malformed trailer"
	case reportsGoAway(text):
		fixed = goAwayText
	default:
		return err
	}

	for _, sentinel := range []error{context.DeadlineExceeded, context.Canceled} {
		if errors.Is(err, sentinel) {
			return fmt.Errorf("%s: %w", fixed, sentinel)
		}
	}

	return errors.New(fixed)
}

// closeQuietly closes a response body whose close error has nothing left to report.
func closeQuietly(body io.Closer) {
	_ = body.Close()
}
