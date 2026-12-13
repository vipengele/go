package httpclient

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// trackedBody is a response body that records how much of it was read and whether it was closed.
type trackedBody struct {
	r      io.Reader
	read   atomic.Int64
	closed atomic.Bool
}

func newTrackedBody(s string) *trackedBody {
	return &trackedBody{r: strings.NewReader(s)}
}

func (b *trackedBody) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	b.read.Add(int64(n))

	return n, err
}

func (b *trackedBody) Close() error {
	b.closed.Store(true)

	return nil
}

// engineReply is an Engine that answers every request with status and body, with the
// Content-Length length (-1 for unknown), and records the last request it received.
type engineReply struct {
	status int
	body   *trackedBody
	length int64

	// header, when set, is the Header the response carries instead of a Content-Type.
	header http.Header

	// transferEncoding is the Response.TransferEncoding the response carries.
	transferEncoding []string

	// request, when set, is the Request the response carries instead of the one received.
	request func(*http.Request) *http.Request

	last atomic.Pointer[http.Request]
}

func (e *engineReply) transport() TransportFunc {
	return func(req *http.Request) (*http.Response, error) {
		e.last.Store(req)

		carried := req
		if e.request != nil {
			carried = e.request(req)
		}

		header := http.Header{"Content-Type": {"text/plain"}}
		if e.header != nil {
			header = e.header
		}

		return &http.Response{
			StatusCode:       e.status,
			Header:           header,
			Body:             e.body,
			ContentLength:    e.length,
			TransferEncoding: e.transferEncoding,
			Request:          carried,
		}, nil
	}
}

func reply(status int, body string) *engineReply {
	return &engineReply{status: status, body: newTrackedBody(body), length: int64(len(body))}
}

func streaming(status int, body string) *engineReply {
	return &engineReply{status: status, body: newTrackedBody(body), length: -1}
}

func clientFor(t *testing.T, e *engineReply, opts ...Option) *Client {
	t.Helper()

	c, err := New(append([]Option{WithEngine(e.transport())}, opts...)...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	return c
}

// terminal runs one of the four terminals and reports its error, closing the response Response
// returns after reading it to its end.
type terminal struct {
	name string
	run  func(*Request) error
}

func allTerminals() []terminal {
	return append(owningTerminals(), terminal{"Response", func(r *Request) error {
		resp, err := r.Response(context.Background())
		if err != nil {
			if resp != nil {
				return fmt.Errorf("non-nil response with error %w", err)
			}

			return err
		}

		defer closeQuietly(resp.Body)

		_, err = io.ReadAll(resp.Body)

		return err
	}})
}

func owningTerminals() []terminal {
	return []terminal{
		{"JSON", func(r *Request) error {
			var out any

			return r.JSON(context.Background(), &out)
		}},
		{"Text", func(r *Request) error {
			_, err := r.Text(context.Background())

			return err
		}},
		{"Do", func(r *Request) error {
			return r.Do(context.Background())
		}},
	}
}

func TestJSONDecodesTheBodyAndClosesIt(t *testing.T) {
	t.Parallel()

	e := reply(http.StatusOK, `{"name":"vipengele","count":3}`)
	c := clientFor(t, e)

	var out struct {
		Name  string `json:"name"`
		Count int    `json:"count"`
	}

	if err := c.Get("https://api.example.com/x").JSON(context.Background(), &out); err != nil {
		t.Fatalf("JSON: %v", err)
	}

	if out.Name != "vipengele" || out.Count != 3 {
		t.Errorf("decoded %+v", out)
	}

	if !e.body.closed.Load() {
		t.Error("the body was not closed")
	}

	if got := e.last.Load().Header.Get("Accept"); got != "application/json" {
		t.Errorf("Accept = %q, want application/json", got)
	}
}

func TestJSONReturnsTheDecoderErrorWhateverItsText(t *testing.T) {
	t.Parallel()

	const field = "server sent GOAWAY and closed the connection"

	e := reply(http.StatusOK, `{"`+field+`":"not a number"}`)
	c := clientFor(t, e)

	var out struct {
		Count int `json:"server sent GOAWAY and closed the connection"`
	}

	err := c.Get("https://api.example.com/x").JSON(context.Background(), &out)

	var typeErr *json.UnmarshalTypeError
	if !errors.As(err, &typeErr) {
		t.Fatalf("JSON error = %v, want a *json.UnmarshalTypeError", err)
	}

	if !strings.Contains(typeErr.Error(), field) {
		t.Errorf("UnmarshalTypeError = %q, want it to name the field %q", typeErr, field)
	}
}

func TestJSONKeepsAnAcceptTheCallerSet(t *testing.T) {
	t.Parallel()

	t.Run("request", func(t *testing.T) {
		t.Parallel()

		e := reply(http.StatusOK, `{}`)
		c := clientFor(t, e)

		var out any
		if err := c.Get("https://api.example.com/x").Header("Accept", "application/vnd.x+json").JSON(context.Background(), &out); err != nil {
			t.Fatalf("JSON: %v", err)
		}

		if got := e.last.Load().Header.Values("Accept"); len(got) != 1 || got[0] != "application/vnd.x+json" {
			t.Errorf("Accept = %q", got)
		}
	})

	t.Run("client", func(t *testing.T) {
		t.Parallel()

		e := reply(http.StatusOK, `{}`)
		c := clientFor(t, e, WithHeader("Accept", "application/problem+json"))

		var out any
		if err := c.Get("https://api.example.com/x").JSON(context.Background(), &out); err != nil {
			t.Fatalf("JSON: %v", err)
		}

		if got := e.last.Load().Header.Values("Accept"); len(got) != 1 || got[0] != "application/problem+json" {
			t.Errorf("Accept = %q", got)
		}
	})
}

func TestJSONOfAnEmptyBodyWrapsEOF(t *testing.T) {
	t.Parallel()

	e := reply(http.StatusOK, "")
	c := clientFor(t, e)

	var out any

	err := c.Get("https://api.example.com/x").JSON(context.Background(), &out)
	if !errors.Is(err, io.EOF) {
		t.Fatalf("JSON error = %v, want one wrapping io.EOF", err)
	}

	if !e.body.closed.Load() {
		t.Error("the body was not closed")
	}
}

func TestTextReturnsTheBody(t *testing.T) {
	t.Parallel()

	e := reply(http.StatusOK, "hello, world")
	c := clientFor(t, e)

	got, err := c.Get("https://api.example.com/x").Text(context.Background())
	if err != nil {
		t.Fatalf("Text: %v", err)
	}

	if got != "hello, world" {
		t.Errorf("Text = %q", got)
	}

	if !e.body.closed.Load() {
		t.Error("the body was not closed")
	}

	if _, ok := e.last.Load().Header["Accept"]; ok {
		t.Error("Text set an Accept header")
	}
}

func TestTerminalsReadABodyUnderAnUnboundedCapOfMaxInt64(t *testing.T) {
	t.Parallel()

	req := func() *Request {
		c := clientFor(t, reply(http.StatusOK, "hello"))

		return c.Get("https://api.example.com/x").MaxResponseBytes(math.MaxInt64)
	}

	got, err := req().Text(context.Background())
	if err != nil || got != "hello" {
		t.Errorf("Text = %q, %v", got, err)
	}

	resp, err := req().Response(context.Background())
	if err != nil {
		t.Fatalf("Response: %v", err)
	}

	data, err := io.ReadAll(resp.Body)
	if err != nil || string(data) != "hello" {
		t.Errorf("ReadAll = %q, %v", data, err)
	}
}

func TestDoReadsTheBodyToItsEndAndClosesIt(t *testing.T) {
	t.Parallel()

	e := streaming(http.StatusNoContent, "ignored")
	c := clientFor(t, e)

	if err := c.Delete("https://api.example.com/x").Do(context.Background()); err != nil {
		t.Fatalf("Do: %v", err)
	}

	if got := e.body.read.Load(); got != int64(len("ignored")) {
		t.Errorf("read %d bytes, want the whole body", got)
	}

	if !e.body.closed.Load() {
		t.Error("the body was not closed")
	}
}

func TestResponseReturnsTheBodyUnread(t *testing.T) {
	t.Parallel()

	e := reply(http.StatusOK, "streamed")
	c := clientFor(t, e)

	resp, err := c.Get("https://api.example.com/x").Response(context.Background())
	if err != nil {
		t.Fatalf("Response: %v", err)
	}

	if e.body.read.Load() != 0 || e.body.closed.Load() {
		t.Fatal("the body was read or closed before Response returned")
	}

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read: %v", err)
	}

	if string(data) != "streamed" {
		t.Errorf("body = %q", data)
	}

	if err := resp.Body.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	if !e.body.closed.Load() {
		t.Error("closing the returned body did not close the response body")
	}
}

func TestResponseReturnsAnErrorStatusWithoutAnError(t *testing.T) {
	t.Parallel()

	e := reply(http.StatusInternalServerError, "boom")
	c := clientFor(t, e)

	resp, err := c.Get("https://api.example.com/x").Response(context.Background())
	if err != nil {
		t.Fatalf("Response: %v", err)
	}

	defer closeQuietly(resp.Body)

	if resp.StatusCode != http.StatusInternalServerError {
		t.Errorf("status = %d", resp.StatusCode)
	}

	data, err := io.ReadAll(resp.Body)
	if err != nil || string(data) != "boom" {
		t.Errorf("body = %q, %v", data, err)
	}
}

func TestResponseCapsTheBodyOfAnErrorStatus(t *testing.T) {
	t.Parallel()

	e := streaming(http.StatusInternalServerError, strings.Repeat("e", 64))
	c := clientFor(t, e, WithMaxResponseBytes(8))

	resp, err := c.Get("https://api.example.com/x").Response(context.Background())
	if err != nil {
		t.Fatalf("Response: %v", err)
	}

	defer closeQuietly(resp.Body)

	data, err := io.ReadAll(resp.Body)

	var tooLarge *ResponseTooLargeError
	if !errors.As(err, &tooLarge) {
		t.Fatalf("error = %v, want a *ResponseTooLargeError", err)
	}

	if tooLarge.Limit != 8 {
		t.Errorf("Limit = %d, want 8", tooLarge.Limit)
	}

	if len(data) > 8 {
		t.Errorf("read %d bytes, want at most the cap of 8", len(data))
	}
}

func TestResponseReturnsAnErrorStatusWithAContentLengthAboveTheCap(t *testing.T) {
	t.Parallel()

	e := reply(http.StatusInternalServerError, strings.Repeat("e", 64))
	c := clientFor(t, e, WithMaxResponseBytes(8))

	resp, err := c.Get("https://api.example.com/x").Response(context.Background())
	if err != nil {
		t.Fatalf("Response: %v", err)
	}

	defer closeQuietly(resp.Body)

	if resp.StatusCode != http.StatusInternalServerError {
		t.Errorf("status = %d", resp.StatusCode)
	}

	if e.body.read.Load() != 0 || e.body.closed.Load() {
		t.Error("the body was read or closed before Response returned")
	}
}

func TestResponseLeavesAnErrorStatusUncappedUnderANegativeCap(t *testing.T) {
	t.Parallel()

	body := strings.Repeat("e", 64)
	e := streaming(http.StatusInternalServerError, body)
	c := clientFor(t, e, WithMaxResponseBytes(-1))

	resp, err := c.Get("https://api.example.com/x").Response(context.Background())
	if err != nil {
		t.Fatalf("Response: %v", err)
	}

	defer closeQuietly(resp.Body)

	if resp.Body != io.ReadCloser(e.body) {
		t.Errorf("body = %T, want the response body unwrapped", resp.Body)
	}

	data, err := io.ReadAll(resp.Body)
	if err != nil || string(data) != body {
		t.Errorf("body = %q, %v", data, err)
	}
}

func TestTerminalsRefuseAContentLengthAboveTheCapBeforeReading(t *testing.T) {
	t.Parallel()

	for _, term := range allTerminals() {
		t.Run(term.name, func(t *testing.T) {
			t.Parallel()

			e := reply(http.StatusOK, `"0123456789"`)
			c := clientFor(t, e, WithMaxResponseBytes(5))

			err := term.run(c.Get("https://api.example.com/x"))

			var tooLarge *ResponseTooLargeError
			if !errors.As(err, &tooLarge) {
				t.Fatalf("error = %v, want a *ResponseTooLargeError", err)
			}

			if tooLarge.Limit != 5 {
				t.Errorf("Limit = %d, want 5", tooLarge.Limit)
			}

			if got := e.body.read.Load(); got != 0 {
				t.Errorf("read %d bytes of the body", got)
			}

			if !e.body.closed.Load() {
				t.Error("the body was not closed")
			}
		})
	}
}

func TestResponseExemptsABodylessResponseFromTheContentLengthRefusal(t *testing.T) {
	t.Parallel()

	const length = 20 << 20

	tests := []struct {
		name    string
		method  string
		status  int
		wantErr bool
	}{
		{"HEAD", http.MethodHead, http.StatusOK, false},
		{"GET 204", http.MethodGet, http.StatusNoContent, false},
		{"GET 304", http.MethodGet, http.StatusNotModified, false},
		{"GET 200", http.MethodGet, http.StatusOK, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			e := &engineReply{status: tt.status, body: newTrackedBody(""), length: length}
			c := clientFor(t, e)

			resp, err := c.Request(tt.method, "https://api.example.com/x").Response(context.Background())

			if tt.wantErr {
				var tooLarge *ResponseTooLargeError
				if !errors.As(err, &tooLarge) {
					t.Fatalf("error = %v, want a *ResponseTooLargeError", err)
				}

				return
			}

			if err != nil {
				t.Fatalf("Response: %v", err)
			}

			defer closeQuietly(resp.Body)

			data, err := io.ReadAll(resp.Body)
			if err != nil || len(data) != 0 {
				t.Errorf("body = %q, %v, want empty", data, err)
			}
		})
	}
}

func TestTerminalsCapABodyOfUnknownLength(t *testing.T) {
	t.Parallel()

	for _, term := range allTerminals() {
		t.Run(term.name, func(t *testing.T) {
			t.Parallel()

			e := streaming(http.StatusOK, `"`+strings.Repeat("a", 64)+`"`)
			c := clientFor(t, e, WithMaxResponseBytes(16))

			err := term.run(c.Get("https://api.example.com/x"))

			var tooLarge *ResponseTooLargeError
			if !errors.As(err, &tooLarge) {
				t.Fatalf("error = %v, want a *ResponseTooLargeError", err)
			}

			if tooLarge.Limit != 16 {
				t.Errorf("Limit = %d, want 16", tooLarge.Limit)
			}

			if got := e.body.read.Load(); got > 17 {
				t.Errorf("read %d bytes, more than one past the cap", got)
			}

			if !e.body.closed.Load() {
				t.Error("the body was not closed")
			}
		})
	}
}

func TestCappedBodyYieldsAtMostTheLimit(t *testing.T) {
	t.Parallel()

	body := &cappedBody{body: newTrackedBody("abcdefgh"), limit: 5}

	data, err := io.ReadAll(body)

	var tooLarge *ResponseTooLargeError
	if !errors.As(err, &tooLarge) {
		t.Fatalf("error = %v, want a *ResponseTooLargeError", err)
	}

	if string(data) != "abcde" {
		t.Errorf("read %q, want the first 5 bytes", data)
	}

	if _, err := body.Read(make([]byte, 4)); !errors.As(err, &tooLarge) {
		t.Errorf("a read after the failure returned %v", err)
	}
}

func TestCappedBodyAcceptsABodyOfExactlyTheLimit(t *testing.T) {
	t.Parallel()

	e := streaming(http.StatusOK, "12345")
	c := clientFor(t, e, WithMaxResponseBytes(5))

	got, err := c.Get("https://api.example.com/x").Text(context.Background())
	if err != nil || got != "12345" {
		t.Errorf("Text = %q, %v", got, err)
	}
}

func TestCapOverrides(t *testing.T) {
	t.Parallel()

	body := strings.Repeat("x", 32)

	cases := []struct {
		name    string
		opts    []Option
		refine  func(*Request) *Request
		refused bool
	}{
		{"client cap", []Option{WithMaxResponseBytes(8)}, nil, true},
		{"request raises the client cap", []Option{WithMaxResponseBytes(8)}, func(r *Request) *Request { return r.MaxResponseBytes(64) }, false},
		{"request removes the client cap", []Option{WithMaxResponseBytes(8)}, func(r *Request) *Request { return r.MaxResponseBytes(-1) }, false},
		{"client without a cap", []Option{WithMaxResponseBytes(-1)}, nil, false},
		{"request lowers the default", nil, func(r *Request) *Request { return r.MaxResponseBytes(8) }, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			for _, e := range []*engineReply{reply(http.StatusOK, body), streaming(http.StatusOK, body)} {
				r := clientFor(t, e, tc.opts...).Get("https://api.example.com/x")
				if tc.refine != nil {
					r = tc.refine(r)
				}

				got, err := r.Text(context.Background())

				var tooLarge *ResponseTooLargeError
				if refused := errors.As(err, &tooLarge); refused != tc.refused {
					t.Errorf("length %d: error = %v, want refused %v", e.length, err, tc.refused)
				}

				if !tc.refused && got != body {
					t.Errorf("length %d: Text = %q", e.length, got)
				}
			}
		})
	}
}

func TestOwningTerminalsReturnAStatusError(t *testing.T) {
	t.Parallel()

	for _, term := range owningTerminals() {
		t.Run(term.name, func(t *testing.T) {
			t.Parallel()

			e := reply(http.StatusNotFound, `{"error":"not found"}`)
			c := clientFor(t, e)

			err := term.run(c.Get("https://api.example.com/items/7"))

			var se *StatusError
			if !errors.As(err, &se) {
				t.Fatalf("error = %v, want a *StatusError", err)
			}

			if se.Method != http.MethodGet || se.StatusCode != http.StatusNotFound || se.URL != "https://api.example.com/items/7" {
				t.Errorf("got Method %q, StatusCode %d, URL %q", se.Method, se.StatusCode, se.URL)
			}

			if !e.body.closed.Load() {
				t.Error("the original body was not closed")
			}

			data, err := io.ReadAll(se.Response.Body)
			if err != nil || string(data) != `{"error":"not found"}` {
				t.Errorf("carried body = %q, %v", data, err)
			}

			if se.Response.StatusCode != http.StatusNotFound || se.Response.Header.Get("Content-Type") != "text/plain" {
				t.Errorf("carried response = %d %v", se.Response.StatusCode, se.Response.Header)
			}

			if strings.Contains(se.Error(), "not found") {
				t.Errorf("Error() quotes the body: %q", se.Error())
			}
		})
	}
}

func TestStatusErrorKeepsTheErrorBodyUpToItsCap(t *testing.T) {
	t.Parallel()

	body := strings.Repeat("e", 100<<10)

	cases := []struct {
		name   string
		refine func(*Request) *Request
		want   int
	}{
		{"default", func(r *Request) *Request { return r }, 64 << 10},
		{"lowered", func(r *Request) *Request { return r.MaxResponseErrorBytes(3) }, 3},
		{"removed", func(r *Request) *Request { return r.MaxResponseErrorBytes(-1) }, len(body)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := streaming(http.StatusBadGateway, body)
			c := clientFor(t, e)

			_, err := tc.refine(c.Get("https://api.example.com/x")).Text(context.Background())

			var se *StatusError
			if !errors.As(err, &se) {
				t.Fatalf("error = %v, want a *StatusError", err)
			}

			data, err := io.ReadAll(se.Response.Body)
			if err != nil {
				t.Fatalf("read: %v", err)
			}

			if len(data) != tc.want || se.Response.ContentLength != int64(tc.want) {
				t.Errorf("kept %d bytes, ContentLength %d, want %d", len(data), se.Response.ContentLength, tc.want)
			}

			if want := tc.want < len(body); se.Truncated != want {
				t.Errorf("Truncated = %t, want %t", se.Truncated, want)
			}

			if !e.body.closed.Load() {
				t.Error("the original body was not closed")
			}
		})
	}
}

func TestStatusErrorCarriesFramingThatMatchesTheKeptBody(t *testing.T) {
	t.Parallel()

	body := strings.Repeat("e", 100<<10)

	cases := []struct {
		name             string
		length           int64
		header           http.Header
		transferEncoding []string
	}{
		{"content length", int64(len(body)), http.Header{"Content-Length": {"102400"}}, nil},
		{"chunked", -1, http.Header{"Transfer-Encoding": {"chunked"}}, []string{"chunked"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := &engineReply{status: http.StatusInternalServerError, body: newTrackedBody(body), length: tc.length, header: tc.header.Clone(), transferEncoding: slices.Clone(tc.transferEncoding)}
			c := clientFor(t, e)

			err := c.Get("https://api.example.com/x").Do(context.Background())

			var se *StatusError
			if !errors.As(err, &se) {
				t.Fatalf("error = %v, want a *StatusError", err)
			}

			kept := 64 << 10
			if got := se.Response.ContentLength; got != int64(kept) {
				t.Errorf("ContentLength = %d, want %d", got, kept)
			}

			if got := se.Response.Header.Get("Content-Length"); got != "65536" {
				t.Errorf("Header Content-Length = %q, want %q", got, "65536")
			}

			if v := se.Response.Header.Values("Transfer-Encoding"); len(v) != 0 {
				t.Errorf("Header Transfer-Encoding = %q, want none", v)
			}

			if len(se.Response.TransferEncoding) != 0 {
				t.Errorf("TransferEncoding = %q, want none", se.Response.TransferEncoding)
			}

			if !reflect.DeepEqual(e.header, tc.header) {
				t.Errorf("the original header = %v, want %v", e.header, tc.header)
			}

			if !slices.Equal(e.transferEncoding, tc.transferEncoding) {
				t.Errorf("the original TransferEncoding = %q, want %q", e.transferEncoding, tc.transferEncoding)
			}
		})
	}
}

func gzipped(t *testing.T, s string) string {
	t.Helper()

	var buf bytes.Buffer

	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write([]byte(s)); err != nil {
		t.Fatalf("gzip write: %v", err)
	}

	if err := zw.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}

	return buf.String()
}

func TestStatusErrorReportsATruncatedBody(t *testing.T) {
	t.Parallel()

	body := gzipped(t, `{"error":"the upstream failed in a way worth describing at length"}`)

	cases := []struct {
		name          string
		cap           int64
		wantTruncated bool
		wantBody      string
	}{
		{"above the cap", 16, true, body[:16]},
		{"one byte above the cap", int64(len(body) - 1), true, body[:len(body)-1]},
		{"exactly the cap", int64(len(body)), false, body},
		{"under the cap", 0, false, body},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			header := http.Header{
				"Content-Encoding": {"gzip"},
				"Content-Length":   {strconv.Itoa(len(body))},
			}
			e := &engineReply{status: http.StatusInternalServerError, body: newTrackedBody(body), length: int64(len(body)), header: header}
			c := clientFor(t, e)

			err := c.Get("https://api.example.com/x").MaxResponseErrorBytes(tc.cap).Do(context.Background())

			var se *StatusError
			if !errors.As(err, &se) {
				t.Fatalf("error = %v, want a *StatusError", err)
			}

			if se.Truncated != tc.wantTruncated {
				t.Errorf("Truncated = %t, want %t", se.Truncated, tc.wantTruncated)
			}

			data, err := io.ReadAll(se.Response.Body)
			if err != nil {
				t.Fatalf("read: %v", err)
			}

			if string(data) != tc.wantBody {
				t.Errorf("body = %q, want %q", data, tc.wantBody)
			}

			if got := se.Response.Header.Get("Content-Encoding"); got != "gzip" {
				t.Errorf("Header Content-Encoding = %q, want gzip", got)
			}

			want := strconv.Itoa(len(tc.wantBody))
			if got := se.Response.Header.Get("Content-Length"); got != want || se.Response.ContentLength != int64(len(tc.wantBody)) {
				t.Errorf("Content-Length = %q, ContentLength = %d, want %s", got, se.Response.ContentLength, want)
			}
		})
	}
}

// rawServer answers every connection with response after reading its request line, then holds the
// connection open until the client closes it when stall is true, or closes it at once, and returns
// its URL.
func rawServer(t *testing.T, response string, stall bool) string {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}

	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}

			go func() {
				defer func() { _ = conn.Close() }()

				r := bufio.NewReader(conn)
				_, _ = r.ReadString('\n')
				_, _ = io.WriteString(conn, response)

				if stall {
					_, _ = io.Copy(io.Discard, r)
				}
			}()
		}
	}()

	return "http://" + ln.Addr().String() + "/x"
}

func TestStatusErrorTruncatesAContentLengthAboveTheCapWithoutReadingPastIt(t *testing.T) {
	t.Parallel()

	const limit = 16

	body := strings.Repeat("e", limit)
	url := rawServer(t, "HTTP/1.1 500 Internal Server Error\r\nContent-Length: 1000\r\n\r\n"+body, true)

	c, err := New(WithEngine(NewClientEngine(&http.Client{})))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	err = c.Get(url).MaxResponseErrorBytes(limit).Do(ctx)

	var se *StatusError
	if !errors.As(err, &se) {
		t.Fatalf("error = %v, want a *StatusError", err)
	}

	if !se.Truncated {
		t.Error("Truncated = false, want true")
	}

	if se.BodyErr != nil {
		t.Errorf("BodyErr = %v, want nil", se.BodyErr)
	}

	data, err := io.ReadAll(se.Response.Body)
	if err != nil {
		t.Fatalf("read: %v", err)
	}

	if string(data) != body {
		t.Errorf("body = %q, want %q", data, body)
	}
}

func TestStatusErrorCarriesTheBodyReadError(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		response string
		wantErr  bool
		wantBody string
	}{
		{"a body cut short", "HTTP/1.1 500 Internal Server Error\r\nContent-Length: 10\r\nConnection: close\r\n\r\nshort", true, "short"},
		{"a whole body", "HTTP/1.1 500 Internal Server Error\r\nContent-Length: 10\r\nConnection: close\r\n\r\nwhole body", false, "whole body"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			url := rawServer(t, tc.response, false)

			c, err := New(WithEngine(NewClientEngine(&http.Client{})))
			if err != nil {
				t.Fatalf("New: %v", err)
			}

			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()

			err = c.Get(url).MaxResponseErrorBytes(64).Do(ctx)

			var se *StatusError
			if !errors.As(err, &se) {
				t.Fatalf("error = %v, want a *StatusError", err)
			}

			if (se.BodyErr != nil) != tc.wantErr {
				t.Errorf("BodyErr = %v, want an error: %t", se.BodyErr, tc.wantErr)
			}

			if se.Truncated {
				t.Error("Truncated = true, want false")
			}

			data, err := io.ReadAll(se.Response.Body)
			if err != nil {
				t.Fatalf("read: %v", err)
			}

			if string(data) != tc.wantBody {
				t.Errorf("body = %q, want %q", data, tc.wantBody)
			}
		})
	}
}

func TestStatusErrorOfAHeadRequestKeepsTheUpstreamContentLength(t *testing.T) {
	t.Parallel()

	e := &engineReply{
		status: http.StatusNotFound,
		body:   newTrackedBody(""),
		length: 4096,
		header: http.Header{"Content-Length": {"4096"}},
	}
	c := clientFor(t, e)

	err := c.Request(http.MethodHead, "https://api.example.com/x").Do(context.Background())

	var se *StatusError
	if !errors.As(err, &se) {
		t.Fatalf("error = %v, want a *StatusError", err)
	}

	if got := se.Response.Header.Get("Content-Length"); got != "4096" {
		t.Errorf("Header Content-Length = %q, want 4096", got)
	}

	if se.Response.ContentLength != 4096 {
		t.Errorf("ContentLength = %d, want 4096", se.Response.ContentLength)
	}

	if se.Truncated {
		t.Error("Truncated = true, want false")
	}

	data, err := io.ReadAll(se.Response.Body)
	if err != nil || len(data) != 0 {
		t.Errorf("body = %q, %v, want empty", data, err)
	}

	if len(se.Response.TransferEncoding) != 0 || len(se.Response.Header.Values("Transfer-Encoding")) != 0 {
		t.Errorf("Transfer-Encoding = %q, %q, want none", se.Response.TransferEncoding, se.Response.Header.Values("Transfer-Encoding"))
	}

	if !e.body.closed.Load() {
		t.Error("the original body was not closed")
	}
}

func TestStatusErrorIgnoresTheResponseCap(t *testing.T) {
	t.Parallel()

	e := reply(http.StatusInternalServerError, strings.Repeat("e", 64))
	c := clientFor(t, e, WithMaxResponseBytes(8))

	err := c.Get("https://api.example.com/x").Do(context.Background())

	var se *StatusError
	if !errors.As(err, &se) {
		t.Fatalf("error = %v, want a *StatusError", err)
	}

	var tooLarge *ResponseTooLargeError
	if errors.As(err, &tooLarge) {
		t.Errorf("error matched a *ResponseTooLargeError: %v", err)
	}

	data, readErr := io.ReadAll(se.Response.Body)
	if readErr != nil {
		t.Fatalf("reading the StatusError body: %v", readErr)
	}

	if want := strings.Repeat("e", 64); string(data) != want {
		t.Errorf("StatusError body = %q, want %q", data, want)
	}

	if se.Response.ContentLength != 64 {
		t.Errorf("ContentLength = %d, want 64", se.Response.ContentLength)
	}
}

func TestStatusErrorCarriesNoSecret(t *testing.T) {
	t.Parallel()

	auth := NewFilter("auth", 10, func(next Transport) Transport {
		return TransportFunc(func(req *http.Request) (*http.Response, error) {
			out := req.Clone(req.Context())
			out.Header.Set("Authorization", "Bearer filter-secret")

			return next.RoundTrip(out)
		})
	})

	e := reply(http.StatusUnauthorized, "denied")
	e.request = func(req *http.Request) *http.Request {
		prev := &http.Response{StatusCode: http.StatusFound, Request: req}

		hop := req.Clone(req.Context())
		hop.Response = prev

		return hop
	}

	c := clientFor(t, e, WithFilter(auth), WithHeader("X-Api-Key", "header-secret"))

	_, err := c.Get("https://alice:pass-secret@api.example.com/v1/items?token=query-secret#frag-secret").
		Header("Cookie", "cookie-secret").
		Text(context.Background())

	var se *StatusError
	if !errors.As(err, &se) {
		t.Fatalf("error = %v, want a *StatusError", err)
	}

	if got := e.last.Load().Header.Get("Authorization"); got != "Bearer filter-secret" {
		t.Fatalf("the filter did not authorise the request: %q", got)
	}

	carried := se.Response.Request
	if carried == nil {
		t.Fatal("the carried response has no Request")
	}

	texts := map[string]string{
		"Error()":              err.Error(),
		"%+v of the error":     fmt.Sprintf("%+v", err),
		"%+v of the StatusErr": fmt.Sprintf("%+v", se),
		"%#v of the URL":       fmt.Sprintf("%#v", se.URL),
		"carried Request.URL":  carried.URL.String(),
		"carried Request":      fmt.Sprintf("%+v", carried.Header),
	}

	for what, text := range texts {
		for _, secret := range []string{"alice", "pass-secret", "query-secret", "frag-secret", "filter-secret", "header-secret", "cookie-secret"} {
			if strings.Contains(text, secret) {
				t.Errorf("%s holds %q: %s", what, secret, text)
			}
		}
	}

	if want := "https://api.example.com/v1/items"; se.URL != want || carried.URL.String() != want {
		t.Errorf("URL = %q, carried URL = %q, want %q", se.URL, carried.URL, want)
	}

	if carried.Method != http.MethodGet {
		t.Errorf("carried Method = %q", carried.Method)
	}

	if len(carried.Header) != 0 {
		t.Errorf("carried Request has headers %v", carried.Header)
	}

	if carried.Response != nil {
		t.Error("the carried Request keeps the redirect chain")
	}
}

func TestStatusErrorNamesTheRequestThatWasSent(t *testing.T) {
	t.Parallel()

	e := reply(http.StatusNotFound, "")
	e.request = func(*http.Request) *http.Request {
		hop, err := http.NewRequest(http.MethodGet, "https://elsewhere.example.com/moved", nil)
		if err != nil {
			panic(err)
		}

		return hop
	}

	c := clientFor(t, e)

	err := c.Post("https://api.example.com/start").BodyBytes([]byte("x"), "text/plain").Do(context.Background())

	var se *StatusError
	if !errors.As(err, &se) {
		t.Fatalf("error = %v, want a *StatusError", err)
	}

	if se.Method != http.MethodPost || se.URL != "https://api.example.com/start" {
		t.Errorf("Method %q, URL %q, want the request that was sent", se.Method, se.URL)
	}

	if se.Response.Request.Method != http.MethodPost || se.Response.Request.URL.String() != "https://api.example.com/start" {
		t.Errorf("carried Request = %s %s", se.Response.Request.Method, se.Response.Request.URL)
	}
}

func TestStatusErrorWithoutAResponseRequest(t *testing.T) {
	t.Parallel()

	e := reply(http.StatusServiceUnavailable, "later")
	e.request = func(*http.Request) *http.Request { return nil }

	c := clientFor(t, e)

	err := c.Get("https://api.example.com/x").Do(context.Background())

	var se *StatusError
	if !errors.As(err, &se) {
		t.Fatalf("error = %v, want a *StatusError", err)
	}

	if se.Response.Request == nil || se.Response.Request.URL.String() != "https://api.example.com/x" {
		t.Errorf("carried Request = %+v", se.Response.Request)
	}
}

func TestTerminalsPassAChainErrorOn(t *testing.T) {
	t.Parallel()

	failure := errors.New("wire down")

	c, err := New(WithEngine(TransportFunc(func(*http.Request) (*http.Response, error) {
		return nil, failure
	})))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	for _, term := range allTerminals() {
		if err := term.run(c.Get("https://api.example.com/x")); !errors.Is(err, failure) {
			t.Errorf("%s: error = %v, want the chain's error", term.name, err)
		}
	}

	resp, err := c.Get("https://api.example.com/x").Response(context.Background())
	if resp != nil || !errors.Is(err, failure) {
		t.Errorf("Response = %v, %v", resp, err)
	}
}

// requestState is a deep copy of what a Request holds, taken so that a change a terminal makes in
// place in the Request's maps, slices or query list shows up. Funcs are compared by address.
type requestState struct {
	client                *Client
	method, rawURL        string
	header                http.Header
	query                 url.Values
	body                  *requestBody
	bodyType              string
	attrs                 []uintptr
	maxResponseBytes      int64
	maxResponseErrorBytes int64
}

func snapshotRequest(r *Request) requestState {
	st := requestState{
		client:                r.client,
		method:                r.method,
		rawURL:                r.rawURL,
		header:                r.header.Clone(),
		query:                 r.query.values(),
		body:                  r.body,
		maxResponseBytes:      r.maxResponseBytes,
		maxResponseErrorBytes: r.maxResponseErrorBytes,
	}

	if r.body != nil {
		st.bodyType = r.body.contentType
	}

	for _, fn := range r.attrs {
		st.attrs = append(st.attrs, reflect.ValueOf(fn).Pointer())
	}

	return st
}

func TestTerminalsLeaveTheRequestUnchanged(t *testing.T) {
	t.Parallel()

	build := func(c *Client) []*Request {
		return []*Request{
			c.Get("https://api.example.com/x"),
			c.Post("https://api.example.com/x").
				Header("X-Trace", "1").
				Query("q", "v").
				Query("q", "w").
				BodyBytes([]byte("payload"), "text/plain").
				Attr(func(*Attributes) {}).
				MaxResponseBytes(4),
		}
	}

	for _, status := range []int{http.StatusOK, http.StatusBadRequest} {
		for _, term := range allTerminals() {
			for i := range 2 {
				c := clientFor(t, reply(status, `{}`))
				r := build(c)[i]
				before := snapshotRequest(r)

				err := term.run(r)

				var se *StatusError

				switch {
				case status == http.StatusOK || term.name == "Response":
					if err != nil {
						t.Errorf("%s on status %d, request %d: error = %v, want nil", term.name, status, i, err)
					}
				case !errors.As(err, &se):
					t.Errorf("%s on status %d, request %d: error = %v, want a *StatusError", term.name, status, i, err)
				}

				if after := snapshotRequest(r); !reflect.DeepEqual(after, before) {
					t.Errorf("%s on status %d, request %d changed the Request: %+v, want %+v", term.name, status, i, after, before)
				}
			}
		}

		for i := range 2 {
			c := clientFor(t, reply(status, `{}`))
			r := build(c)[i]

			resp, err := r.Response(context.Background())
			if err != nil {
				t.Fatalf("Response on status %d, request %d: %v", status, i, err)
			}

			_ = resp.Body.Close()

			if resp.StatusCode != status {
				t.Errorf("Response status = %d, want %d", resp.StatusCode, status)
			}
		}
	}
}

// trailerServer serves a chunked 200 response whose trailer line is malformed and holds secret,
// and returns its URL.
func trailerServer(t *testing.T, secret string) string {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}

	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}

			go func() {
				defer func() { _ = conn.Close() }()

				_, _ = bufio.NewReader(conn).ReadString('\n')
				_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\nTrailer: X-T\r\nConnection: close\r\n\r\n"+
					"5\r\n12345\r\n0\r\n"+"bad trailer "+secret+"\r\n\r\n")
			}()
		}
	}()

	return "http://" + ln.Addr().String() + "/x"
}

func TestOwningTerminalsRedactAMalformedTrailer(t *testing.T) {
	t.Parallel()

	const secret = "SECRET-TRAILER-MARKER"

	url := trailerServer(t, secret)

	for _, term := range owningTerminals() {
		t.Run(term.name, func(t *testing.T) {
			t.Parallel()

			c, err := New(WithEngine(NewClientEngine(&http.Client{})))
			if err != nil {
				t.Fatalf("New: %v", err)
			}

			err = term.run(c.Get(url))
			if err == nil {
				t.Fatal("error = nil, want a body read error")
			}

			if strings.Contains(err.Error(), secret) {
				t.Errorf("error %q carries the trailer line", err)
			}

			const want = "the response carried a malformed trailer"

			if !strings.Contains(err.Error(), want) {
				t.Errorf("error %q does not contain %q", err, want)
			}
		})
	}
}

// writeH2Frame writes one HTTP/2 frame of the given type, flags and stream to w.
func writeH2Frame(w io.Writer, frameType, flags byte, stream uint32, payload []byte) error {
	header := make([]byte, 9, 9+len(payload))
	header[0], header[1], header[2] = byte(len(payload)>>16), byte(len(payload)>>8), byte(len(payload))
	header[3], header[4] = frameType, flags
	binary.BigEndian.PutUint32(header[5:], stream&0x7fffffff)

	_, err := w.Write(append(header, payload...))

	return err
}

// hpackLiteral encodes one header field as an HPACK literal without indexing, with a new name and
// no Huffman coding. Both strings are shorter than 127 bytes.
func hpackLiteral(name, value string) []byte {
	field := []byte{0x00, byte(len(name))}
	field = append(field, name...)
	field = append(field, byte(len(value)))

	return append(field, value...)
}

// serveH2Trailer speaks HTTP/2 on conn: it answers every request stream with a 200, the body
// "1" and a trailer block holding the field name, value. A JSON number is complete only at the
// next byte, so the JSON terminal reads on into the trailer.
func serveH2Trailer(conn *tls.Conn, name, value string) {
	// 0x88 is the HPACK static-table entry for ":status: 200".
	serveH2(conn, []byte{0x88}, hpackLiteral(name, value))
}

// serveH2Header speaks HTTP/2 on conn: it answers every request stream with a 200 whose header
// block also holds the field name, value, and the body "1".
func serveH2Header(conn *tls.Conn, name, value string) {
	serveH2(conn, append([]byte{0x88}, hpackLiteral(name, value)...), nil)
}

// HTTP/2 frame types and flags the hand-written responders use.
const (
	h2FrameData     = 0x0
	h2FrameHeaders  = 0x1
	h2FrameSettings = 0x4
	h2FrameGoAway   = 0x7
	h2FlagEndStream = 0x1
	h2FlagAck       = 0x1
	h2FlagEndHdrs   = 0x4
)

// serveH2 speaks HTTP/2 on conn: it answers every request stream with the header block fields,
// the body "1" and, when trailer is not nil, the trailer block trailer. net/http's HTTP/2 server
// drops an invalid field before writing it, so the frames are written by hand.
func serveH2(conn *tls.Conn, fields, trailer []byte) {
	serveH2Streams(conn, func(stream uint32) error {
		if trailer == nil {
			return errors.Join(
				writeH2Frame(conn, h2FrameHeaders, h2FlagEndHdrs, stream, fields),
				writeH2Frame(conn, h2FrameData, h2FlagEndStream, stream, []byte("1")),
			)
		}

		return errors.Join(
			writeH2Frame(conn, h2FrameHeaders, h2FlagEndHdrs, stream, fields),
			writeH2Frame(conn, h2FrameData, 0, stream, []byte("1")),
			writeH2Frame(conn, h2FrameHeaders, h2FlagEndHdrs|h2FlagEndStream, stream, trailer),
		)
	})
}

// errH2Done ends serveH2Streams once a responder has closed the connection's write side.
var errH2Done = errors.New("responder done")

// serveH2GoAway speaks HTTP/2 on conn: it answers the first request stream with a GOAWAY frame
// carrying debug, which names that stream as processed, and closes its side of the connection.
// With fields not nil it first sends the header block fields and the body "1", leaving the stream
// open, so the GOAWAY ends the body; otherwise it ends the request before its response headers.
// net/http's HTTP/2 transport then fails the stream with an error that quotes debug.
func serveH2GoAway(conn *tls.Conn, fields []byte, debug string) {
	serveH2Streams(conn, func(stream uint32) error {
		var err error
		if fields != nil {
			err = errors.Join(
				writeH2Frame(conn, h2FrameHeaders, h2FlagEndHdrs, stream, fields),
				writeH2Frame(conn, h2FrameData, 0, stream, []byte("1")),
			)
		}

		// The payload is the last stream ID, the error code NO_ERROR and the debug data.
		payload := binary.BigEndian.AppendUint32(nil, stream)
		payload = binary.BigEndian.AppendUint32(payload, 0)
		payload = append(payload, debug...)

		if err = errors.Join(err, writeH2Frame(conn, h2FrameGoAway, 0, 0, payload)); err != nil {
			return err
		}

		// A close_notify ends the client's reads at EOF, after the GOAWAY, and the client then
		// closes the connection. Closing it here with unread client frames would reset it and could
		// discard the GOAWAY before the client reads it.
		if err = conn.CloseWrite(); err != nil {
			return err
		}

		_, _ = io.Copy(io.Discard, conn)

		return errH2Done
	})
}

// serveH2Streams speaks HTTP/2 on conn: it reads the client's preface and frames, acknowledges
// its settings and calls respond with the stream of every request header block, until a read
// fails or respond returns an error.
func serveH2Streams(conn *tls.Conn, respond func(stream uint32) error) {
	defer func() { _ = conn.Close() }()

	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))

	r := bufio.NewReader(conn)
	if _, err := io.ReadFull(r, make([]byte, len(http2ClientPreface))); err != nil {
		return
	}

	if writeH2Frame(conn, h2FrameSettings, 0, 0, nil) != nil {
		return
	}

	for {
		header := make([]byte, 9)
		if _, err := io.ReadFull(r, header); err != nil {
			return
		}

		length := int(header[0])<<16 | int(header[1])<<8 | int(header[2])
		if _, err := io.ReadFull(r, make([]byte, length)); err != nil {
			return
		}

		frameType, flags, stream := header[3], header[4], binary.BigEndian.Uint32(header[5:])&0x7fffffff

		var err error

		switch {
		case frameType == h2FrameSettings && flags&h2FlagAck == 0:
			err = writeH2Frame(conn, h2FrameSettings, h2FlagAck, 0, nil)
		case frameType == h2FrameHeaders:
			err = respond(stream)
		}

		if err != nil {
			return
		}
	}
}

const http2ClientPreface = "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"

func TestOwningTerminalsRedactAMalformedHTTP2Trailer(t *testing.T) {
	t.Parallel()

	const secret = "secret-h2-trailer-marker"

	for caseName, field := range map[string][2]string{
		"name":          {"bad trailer " + secret, "v"},
		"value":         {"x-" + secret, "bad\x01value"},
		"pseudo-header": {":x-" + secret, "v"},
	} {
		t.Run(caseName, func(t *testing.T) {
			t.Parallel()

			server := httptest.NewUnstartedServer(http.NotFoundHandler())
			server.EnableHTTP2 = true
			server.Config.TLSNextProto = map[string]func(*http.Server, *tls.Conn, http.Handler){
				"h2": func(_ *http.Server, conn *tls.Conn, _ http.Handler) {
					serveH2Trailer(conn, field[0], field[1])
				},
			}
			server.StartTLS()
			t.Cleanup(server.Close)

			roots := x509.NewCertPool()
			roots.AddCert(server.Certificate())

			transport := defaultTransport()
			transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
			t.Cleanup(transport.CloseIdleConnections)

			c, err := New(WithEngine(newEngine(transport, RedirectPolicy{})))
			if err != nil {
				t.Fatalf("New: %v", err)
			}

			for _, term := range owningTerminals() {
				err := term.run(c.Get(server.URL + "/x"))
				if err == nil {
					t.Fatalf("%s error = nil, want a body read error", term.name)
				}

				if strings.Contains(err.Error(), secret) {
					t.Errorf("%s error %q carries the trailer field", term.name, err)
				}

				if !strings.Contains(err.Error(), "malformed trailer") {
					t.Errorf("%s error %q, want it to name the malformed trailer", term.name, err)
				}
			}
		})
	}
}

// goAwayClient returns a Client over the default Engine's transport, trusting a TLS server whose
// HTTP/2 connections serveH2GoAway answers with fields and debug.
func goAwayClient(t *testing.T, fields []byte, debug string) (*Client, string) {
	t.Helper()

	server := httptest.NewUnstartedServer(http.NotFoundHandler())
	server.EnableHTTP2 = true
	server.Config.TLSNextProto = map[string]func(*http.Server, *tls.Conn, http.Handler){
		"h2": func(_ *http.Server, conn *tls.Conn, _ http.Handler) {
			serveH2GoAway(conn, fields, debug)
		},
	}
	server.StartTLS()
	t.Cleanup(server.Close)

	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())

	transport := defaultTransport()
	transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	t.Cleanup(transport.CloseIdleConnections)

	c, err := New(WithEngine(newEngine(transport, RedirectPolicy{})))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	return c, server.URL + "/x"
}

func TestOwningTerminalsRedactAnHTTP2GoAwayEndingTheBody(t *testing.T) {
	t.Parallel()

	const secret = "secret-h2-goaway-marker"

	for _, term := range owningTerminals() {
		t.Run(term.name, func(t *testing.T) {
			t.Parallel()

			// 0x88 is the HPACK static-table entry for ":status: 200".
			c, url := goAwayClient(t, []byte{0x88}, secret)

			err := term.run(c.Get(url))
			if err == nil {
				t.Fatal("error = nil, want a body read error")
			}

			if strings.Contains(err.Error(), secret) {
				t.Errorf("error %q carries the GOAWAY debug data", err)
			}

			if !strings.Contains(err.Error(), "GOAWAY") {
				t.Errorf("error %q, want it to name the GOAWAY", err)
			}
		})
	}
}

func TestStatusErrorRedactsAnHTTP2GoAwayEndingTheBody(t *testing.T) {
	t.Parallel()

	const secret = "secret-h2-goaway-marker"

	// 0x8e is the HPACK static-table entry for ":status: 500".
	c, url := goAwayClient(t, []byte{0x8e}, secret)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	err := c.Get(url).Do(ctx)

	var se *StatusError
	if !errors.As(err, &se) {
		t.Fatalf("error = %v, want a *StatusError", err)
	}

	if se.BodyErr == nil {
		t.Fatal("BodyErr = nil, want the GOAWAY")
	}

	if strings.Contains(se.BodyErr.Error(), secret) || strings.Contains(err.Error(), secret) {
		t.Errorf("BodyErr %q carries the GOAWAY debug data", se.BodyErr)
	}

	if !strings.Contains(se.BodyErr.Error(), "GOAWAY") {
		t.Errorf("BodyErr %q, want it to name the GOAWAY", se.BodyErr)
	}
}

// timeoutReadError is a body read error shaped like the one net/http's client timeout returns: a
// timeout that matches context.DeadlineExceeded and keeps the text of the read error it ends.
type timeoutReadError struct {
	text string
}

func (e *timeoutReadError) Error() string   { return e.text }
func (*timeoutReadError) Timeout() bool     { return true }
func (*timeoutReadError) Is(err error) bool { return err == context.DeadlineExceeded }

func TestBodyErrorRedactionRedactsATimeoutQuotingWhatTheServerSent(t *testing.T) {
	t.Parallel()

	const secret = "secret-timeout-marker"

	for name, text := range map[string]string{
		"HTTP/1 trailer": `malformed MIME header line: bad ` + secret,
		"HTTP/2 trailer": `stream error: stream ID 1; PROTOCOL_ERROR; invalid header field name "` + secret + `"`,
		"GOAWAY":         `http2: server sent GOAWAY and closed the connection; LastStreamID=1, ErrCode=NO_ERROR, debug="` + secret + `"`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			err := &timeoutReadError{text: text + " (Client.Timeout or context cancellation while reading body)"}

			got := redactBodyError(err)

			if strings.Contains(got.Error(), secret) {
				t.Errorf("redactBodyError = %q, carries the quoted text", got)
			}

			if !errors.Is(got, context.DeadlineExceeded) {
				t.Errorf("redactBodyError = %v, want it to match context.DeadlineExceeded", got)
			}
		})
	}
}

func TestBodyErrorRedactionKeepsMatchableErrors(t *testing.T) {
	t.Parallel()

	c := clientFor(t, reply(http.StatusOK, "0123456789"))

	_, err := c.Get("https://api.example.com/x").MaxResponseBytes(4).Text(context.Background())

	var tooLarge *ResponseTooLargeError
	if !errors.As(err, &tooLarge) {
		t.Errorf("Text error = %v, want a *ResponseTooLargeError", err)
	}

	for _, cause := range []error{context.Canceled, context.DeadlineExceeded, io.ErrUnexpectedEOF} {
		if got := redactBodyError(fmt.Errorf("wrapped: %w", cause)); !errors.Is(got, cause) {
			t.Errorf("redactBodyError(%v) = %v, want it to match", cause, got)
		}
	}
}

// duplexBody is a response body with a write side, like the body of a 101 Switching Protocols
// response.
type duplexBody struct {
	*trackedBody
	written strings.Builder
}

func (d *duplexBody) Write(p []byte) (int, error) {
	return d.written.Write(p)
}

func switchingProtocols(body io.ReadCloser) TransportFunc {
	return func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode:    http.StatusSwitchingProtocols,
			Header:        http.Header{},
			Body:          body,
			ContentLength: -1,
			Request:       req,
		}, nil
	}
}

func TestResponseKeepsTheWriteSideOfAWritableBody(t *testing.T) {
	t.Parallel()

	body := &duplexBody{trackedBody: newTrackedBody("abcdefgh")}

	c, err := New(WithEngine(switchingProtocols(body)), WithMaxResponseBytes(5))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	resp, err := c.Get("https://api.example.com/x").Response(context.Background())
	if err != nil {
		t.Fatalf("Response: %v", err)
	}

	rwc, ok := resp.Body.(io.ReadWriteCloser)
	if !ok {
		t.Fatalf("body %T is not an io.ReadWriteCloser", resp.Body)
	}

	if _, err := rwc.Write([]byte("ping")); err != nil {
		t.Fatalf("Write: %v", err)
	}

	if body.written.String() != "ping" {
		t.Errorf("original body received %q", body.written.String())
	}

	var tooLarge *ResponseTooLargeError

	if _, err := io.ReadAll(rwc); !errors.As(err, &tooLarge) {
		t.Errorf("read past the cap = %v, want a *ResponseTooLargeError", err)
	}
}

func TestResponseLeavesAPlainBodyWithoutAWriteSide(t *testing.T) {
	t.Parallel()

	c, err := New(WithEngine(switchingProtocols(newTrackedBody("abc"))))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	resp, err := c.Get("https://api.example.com/x").Response(context.Background())
	if err != nil {
		t.Fatalf("Response: %v", err)
	}

	if _, ok := resp.Body.(io.Writer); ok {
		t.Errorf("body %T is a writer", resp.Body)
	}
}

func TestTextReturnsAnEmptyStringWithAnError(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		e    *engineReply
		opts []Option
	}{
		{"status error", reply(http.StatusInternalServerError, "boom"), nil},
		{"body over the cap", streaming(http.StatusOK, strings.Repeat("a", 64)), []Option{WithMaxResponseBytes(8)}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := clientFor(t, tc.e, tc.opts...).Get("https://api.example.com/x").Text(context.Background())
			if err == nil {
				t.Fatal("Text returned no error")
			}

			if got != "" {
				t.Errorf("Text = %q with error %v, want an empty string", got, err)
			}
		})
	}
}

func TestOwningTerminalsReturnAStatusErrorFor400(t *testing.T) {
	t.Parallel()

	for _, term := range owningTerminals() {
		t.Run(term.name, func(t *testing.T) {
			t.Parallel()

			e := reply(http.StatusBadRequest, `"bad"`)
			c := clientFor(t, e)

			var se *StatusError
			if err := term.run(c.Get("https://api.example.com/x")); !errors.As(err, &se) || se.StatusCode != http.StatusBadRequest {
				t.Errorf("error = %v, want a *StatusError of status 400", err)
			}
		})
	}
}

func TestOwningTerminalsSucceedFor399(t *testing.T) {
	t.Parallel()

	for _, term := range owningTerminals() {
		t.Run(term.name, func(t *testing.T) {
			t.Parallel()

			e := reply(http.StatusBadRequest-1, `"ok"`)
			c := clientFor(t, e)

			if err := term.run(c.Get("https://api.example.com/x")); err != nil {
				t.Errorf("error = %v, want none below 400", err)
			}
		})
	}
}

func TestResponseReturnsA400WithAContentLengthAboveTheCap(t *testing.T) {
	t.Parallel()

	e := reply(http.StatusBadRequest, strings.Repeat("e", 64))
	c := clientFor(t, e, WithMaxResponseBytes(8))

	resp, err := c.Get("https://api.example.com/x").Response(context.Background())
	if err != nil {
		t.Fatalf("Response: %v", err)
	}

	defer closeQuietly(resp.Body)

	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", resp.StatusCode)
	}
}

func TestTerminalsAcceptAContentLengthOfExactlyTheCap(t *testing.T) {
	t.Parallel()

	for _, term := range allTerminals() {
		t.Run(term.name, func(t *testing.T) {
			t.Parallel()

			e := reply(http.StatusOK, `"123"`)
			c := clientFor(t, e, WithMaxResponseBytes(5))

			if err := term.run(c.Get("https://api.example.com/x")); err != nil {
				t.Errorf("error = %v, want a Content-Length equal to the cap accepted", err)
			}
		})
	}
}

func TestCappedBodyReadFillsNoMoreThanTheBuffer(t *testing.T) {
	t.Parallel()

	// The buffer has spare capacity, so a read past len(p) would succeed and show.
	src := newTrackedBody("abcdef")
	body := &cappedBody{body: src, limit: 3}
	p := make([]byte, 3, 16)

	n, err := body.Read(p)
	if n != 3 || err != nil || string(p[:n]) != "abc" {
		t.Errorf("Read = %d, %v (%q), want 3, nil (\"abc\")", n, err, p[:n])
	}

	if got := src.read.Load(); got != 3 {
		t.Errorf("read %d bytes of the body, want the 3 that fit the buffer", got)
	}
}

func TestCappedBodyReadsOneBytePastTheLimitToFail(t *testing.T) {
	t.Parallel()

	src := newTrackedBody("abcdef")
	body := &cappedBody{body: src, limit: 2}

	n, err := body.Read(make([]byte, 8))

	var tooLarge *ResponseTooLargeError
	if n != 2 || !errors.As(err, &tooLarge) {
		t.Errorf("Read = %d, %v, want 2 and a *ResponseTooLargeError", n, err)
	}

	if got := src.read.Load(); got != 3 {
		t.Errorf("read %d bytes of the body, want the limit plus one", got)
	}
}

// upgradeServer answers every request with a 101 Switching Protocols carrying Connection: Upgrade,
// then stays silent on the connection. It returns its URL and a channel that receives once for each
// connection the client closes.
func upgradeServer(t *testing.T) (string, <-chan struct{}) {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}

	t.Cleanup(func() { _ = ln.Close() })

	closed := make(chan struct{}, 8)

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}

			go func() {
				defer func() { _ = conn.Close() }()

				br := bufio.NewReader(conn)

				for {
					line, err := br.ReadString('\n')
					if err != nil {
						return
					}

					if line == "\r\n" {
						break
					}
				}

				_, _ = io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: x\r\n\r\n")

				// The server sends nothing more; a read ends only when the client closes the connection.
				_, _ = io.Copy(io.Discard, br)
				closed <- struct{}{}
			}()
		}
	}()

	return "http://" + ln.Addr().String() + "/x", closed
}

func upgradeRequest(t *testing.T, url string) *Request {
	t.Helper()

	c, err := New(WithEngine(NewClientEngine(&http.Client{})))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	return c.Get(url).Header("Connection", "Upgrade").Header("Upgrade", "x")
}

func TestOwningTerminalsRefuseASwitchingProtocolsResponse(t *testing.T) {
	t.Parallel()

	terminals := []terminal{
		{"JSON", func(r *Request) error {
			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			defer cancel()

			var out any

			return r.JSON(ctx, &out)
		}},
		{"Text", func(r *Request) error {
			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			defer cancel()

			_, err := r.Text(ctx)

			return err
		}},
		{"Do", func(r *Request) error {
			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			defer cancel()

			return r.Do(ctx)
		}},
	}

	for _, term := range terminals {
		t.Run(term.name, func(t *testing.T) {
			t.Parallel()

			url, closed := upgradeServer(t)

			done := make(chan error, 1)

			go func() { done <- term.run(upgradeRequest(t, url)) }()

			select {
			case err := <-done:
				if err == nil || !strings.Contains(err.Error(), "switched protocols") {
					t.Errorf("error = %v, want the switched-protocols error", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("terminal blocked past its deadline on an upgraded connection")
			}

			select {
			case <-closed:
			case <-time.After(2 * time.Second):
				t.Error("the upgraded connection was not closed")
			}
		})
	}
}

func TestResponseReturnsASwitchingProtocolsResponse(t *testing.T) {
	t.Parallel()

	url, closed := upgradeServer(t)

	resp, err := upgradeRequest(t, url).Response(context.Background())
	if err != nil {
		t.Fatalf("Response: %v", err)
	}

	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Errorf("status = %d, want %d", resp.StatusCode, http.StatusSwitchingProtocols)
	}

	if _, ok := resp.Body.(io.ReadWriteCloser); !ok {
		t.Errorf("body %T is not an io.ReadWriteCloser", resp.Body)
	}

	closeQuietly(resp.Body)

	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Error("closing the body left the upgraded connection open")
	}
}

// halfCloseServer answers every request with a 101 Switching Protocols, then reads the connection
// to its end and answers what it read, prefixed with "got ", before closing. A client sees the
// answer only once it has half-closed its write side.
func halfCloseServer(t *testing.T) string {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}

	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}

			go func() {
				defer func() { _ = conn.Close() }()

				br := bufio.NewReader(conn)

				for {
					line, err := br.ReadString('\n')
					if err != nil {
						return
					}

					if line == "\r\n" {
						break
					}
				}

				_, _ = io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: x\r\n\r\n")

				data, err := io.ReadAll(br)
				if err != nil {
					return
				}

				_, _ = io.WriteString(conn, "got "+string(data))
			}()
		}
	}()

	return "http://" + ln.Addr().String() + "/x"
}

func TestResponseUpgradedBodyHalfCloses(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	resp, err := upgradeRequest(t, halfCloseServer(t)).Response(ctx)
	if err != nil {
		t.Fatalf("Response: %v", err)
	}

	defer closeQuietly(resp.Body)

	body, ok := resp.Body.(interface {
		io.ReadWriteCloser
		CloseWrite() error
	})
	if !ok {
		t.Fatalf("body %T does not implement io.ReadWriteCloser and CloseWrite", resp.Body)
	}

	if _, err := io.WriteString(body, "ping"); err != nil {
		t.Fatalf("Write: %v", err)
	}

	if err := body.CloseWrite(); err != nil {
		t.Fatalf("CloseWrite: %v", err)
	}

	data, err := io.ReadAll(body)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}

	if got := string(data); got != "got ping" {
		t.Errorf("read %q, want %q", got, "got ping")
	}
}

func TestResponseUpgradedBodyReadEndsAtTheContextDeadline(t *testing.T) {
	t.Parallel()

	url, closed := upgradeServer(t)

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	resp, err := upgradeRequest(t, url).Response(ctx)
	if err != nil {
		t.Fatalf("Response: %v", err)
	}

	defer closeQuietly(resp.Body)

	done := make(chan error, 1)

	go func() {
		_, err := resp.Body.Read(make([]byte, 1))
		done <- err
	}()

	select {
	case err := <-done:
		if err == nil {
			t.Error("Read on a silent peer returned no error after the deadline")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Read on an upgraded connection blocked past the context deadline")
	}

	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Error("the upgraded connection was not closed when the context ended")
	}
}

// countingBody is an io.ReadWriteCloser with CloseWrite that counts its Close calls.
type countingBody struct {
	closes atomic.Int32
}

func (*countingBody) Read([]byte) (int, error)    { return 0, io.EOF }
func (*countingBody) Write(p []byte) (int, error) { return len(p), nil }
func (*countingBody) CloseWrite() error           { return nil }

func (b *countingBody) Close() error {
	b.closes.Add(1)

	return nil
}

func TestCloseWhenDoneClosesTheBodyOnceWhenClosedBeforeTheContextEnds(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())

	src := &countingBody{}
	body := closeWhenDone(ctx, src)

	if _, ok := body.(interface {
		io.ReadWriteCloser
		CloseWrite() error
	}); !ok {
		t.Errorf("body %T does not keep Write and CloseWrite", body)
	}

	if err := body.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	cancel()

	if err := body.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}

	// The context's AfterFunc runs in its own goroutine; give a close it wrongly starts time to land.
	time.Sleep(50 * time.Millisecond)

	if got := src.closes.Load(); got != 1 {
		t.Errorf("body closed %d times, want 1", got)
	}
}

func TestCloseWhenDoneClosesTheBodyWhenTheContextEnds(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())

	src := &countingBody{}
	body := closeWhenDone(ctx, src)

	cancel()

	deadline := time.Now().Add(2 * time.Second)
	for src.closes.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}

	// The cancellation alone must have closed the body, before any Close of the test's own.
	if got := src.closes.Load(); got != 1 {
		t.Fatalf("body closed %d times after the context ended, want 1", got)
	}

	if err := body.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	if got := src.closes.Load(); got != 1 {
		t.Errorf("body closed %d times, want 1", got)
	}
}

func TestOwningTerminalsCloseTheBodyOfASwitchingProtocolsResponse(t *testing.T) {
	t.Parallel()

	for _, term := range owningTerminals() {
		t.Run(term.name, func(t *testing.T) {
			t.Parallel()

			body := &countingBody{}

			c, err := New(WithEngine(switchingProtocols(body)))
			if err != nil {
				t.Fatalf("New: %v", err)
			}

			if err := term.run(c.Get("https://api.example.com/x")); err == nil {
				t.Fatal("a switching-protocols response returned no error")
			}

			if got := body.closes.Load(); got != 1 {
				t.Errorf("body closed %d times, want 1", got)
			}
		})
	}
}

func TestStatusErrorKeepsTheWholeBodyUnderAnUnboundedCapOfMaxInt64(t *testing.T) {
	t.Parallel()

	for _, e := range []*engineReply{reply(http.StatusBadGateway, "upstream"), streaming(http.StatusBadGateway, "upstream")} {
		c := clientFor(t, e)

		_, err := c.Get("https://api.example.com/x").MaxResponseErrorBytes(math.MaxInt64).Text(context.Background())

		var se *StatusError
		if !errors.As(err, &se) {
			t.Fatalf("error = %v, want a *StatusError", err)
		}

		data, err := io.ReadAll(se.Response.Body)
		if err != nil || string(data) != "upstream" {
			t.Errorf("kept %q, %v, want %q", data, err, "upstream")
		}

		if se.Truncated {
			t.Error("Truncated = true for a body under the cap")
		}
	}
}

// afterFuncContext is a context that never ends and takes the callbacks context.AfterFunc
// schedules on it, counting how many are registered and how many are stopped. context.AfterFunc
// hands a callback to the AfterFunc method of a context whose Done channel is non-nil and is not
// one of the context package's own.
type afterFuncContext struct {
	context.Context

	done       chan struct{}
	registered atomic.Int32
	stopped    atomic.Int32
}

func newAfterFuncContext() *afterFuncContext {
	return &afterFuncContext{Context: context.Background(), done: make(chan struct{})}
}

func (c *afterFuncContext) Done() <-chan struct{} {
	return c.done
}

func (c *afterFuncContext) AfterFunc(func()) func() bool {
	c.registered.Add(1)

	var once atomic.Bool

	return func() bool {
		if !once.CompareAndSwap(false, true) {
			return false
		}

		c.stopped.Add(1)

		return true
	}
}

func TestCloseWhenDoneStopsWatchingTheContextOnClose(t *testing.T) {
	t.Parallel()

	ctx := newAfterFuncContext()

	body := closeWhenDone(ctx, &countingBody{})

	if got := ctx.registered.Load(); got != 1 {
		t.Fatalf("%d callbacks registered on the context, want 1", got)
	}

	if err := body.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Without the stop, the callback and the body it closes stay held by the context until it ends.
	if got := ctx.stopped.Load(); got != 1 {
		t.Errorf("%d callbacks stopped by Close, want 1", got)
	}
}
