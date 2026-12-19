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

// maxEventBytes is the most a response body with status below 400 carries between two event delimiters: the
// size the Accumulator bounds a whole response to, plus 64 KiB for the JSON that frames it. The SDK decodes
// every such body of a streaming call as an event stream, whatever its Content-Type, and appends the data
// lines of one event to a single buffer until the blank line that ends it, so without this cap a body that
// never sends one grows memory until the context ends.
const maxEventBytes = maxHeldBytes + 64<<10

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
	} else if err == nil {
		resp.Body = &eventCappedBody{body: resp.Body, limit: maxEventBytes}
	}
	return resp, err
}

// errEventTooLarge is the error reading an eventCappedBody returns once one event passes the limit. It carries
// none of the body.
type errEventTooLarge struct{}

func (errEventTooLarge) Error() string { return "anthropic: response event exceeds the size limit" }

// eventCappedBody reads body and fails with errEventTooLarge once more than limit bytes arrive without an event
// delimiter, a blank line. The SDK splits lines at "\n" and drops one "\r" before it, so a blank line is "\n\n"
// or "\n\r\n" ("\r\n\r\n" included); "\r\r" ends no line there and resets nothing here. A stream of events
// each within the limit reads to its end however long it runs.
type eventCappedBody struct {
	body  io.ReadCloser
	limit int
	n     int   // bytes since the last delimiter
	tail  int   // 1 after "\n", 2 after "\n\r", 0 otherwise
	err   error // errEventTooLarge once the limit is passed
}

func (b *eventCappedBody) Read(p []byte) (int, error) {
	if b.err != nil {
		return 0, b.err
	}
	n, err := b.body.Read(p)
	for _, c := range p[:n] {
		switch {
		case c == '\n' && b.tail != 0:
			b.n, b.tail = 0, 1
			continue
		case c == '\n':
			b.tail = 1
		case c == '\r' && b.tail == 1:
			b.tail = 2
		default:
			b.tail = 0
		}
		// A "\r" right after a line's "\n" may open a CRLF blank line, whose "\n" resets the count, so it
		// alone may pass the limit by one: an event of exactly limit bytes then reads the same with either
		// framing. Any byte other than that "\n" leaves the count over the limit and fails.
		if b.n++; b.n > b.limit && (b.tail != 2 || b.n != b.limit+1) {
			b.err = errEventTooLarge{}
			return 0, b.err
		}
	}
	return n, err
}

func (b *eventCappedBody) Close() error { return b.body.Close() }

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
