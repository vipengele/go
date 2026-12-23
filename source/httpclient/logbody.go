package httpclient

import (
	"io"
	"log/slog"
	"net/http"
	"sync"

	"go.vipengele.org/commons/logging"
)

// hasBody reports whether body can hold bytes, which neither a nil body nor http.NoBody does.
func hasBody(body io.ReadCloser) bool {
	return body != nil && body != http.NoBody
}

// A loggedBody is the copy of one body, taken as the body is read. net/http can still be sending a
// request body when the record is written, so its fields are guarded by mu. It keeps no byte of a
// body longer than limit, only the count.
type loggedBody struct {
	mediaType string
	// declared is the Content-Length of the body, 0 or below when it is unknown.
	declared int64
	// limit is the most bytes kept; unlimited is no cap.
	limit int64

	mu sync.Mutex
	// opened counts the readers copy returned, and current is the number of the one being copied.
	opened, current int
	data            []byte
	size            int64
	ended           bool
}

func newLoggedBody(header http.Header, declared, limit int64) *loggedBody {
	return &loggedBody{mediaType: header.Get("Content-Type"), declared: declared, limit: limit}
}

// logRequestBody returns a clone of req whose body is copied into the returned loggedBody as it is
// sent. A body that net/http opens with GetBody, to follow a redirect or to send again on another
// connection, takes the place of the one before it once it is read.
func logRequestBody(req *http.Request, limit int64) (*http.Request, *loggedBody) {
	b := newLoggedBody(req.Header, req.ContentLength, limit)

	clone := req.WithContext(req.Context())
	clone.Body = b.copy(req.Body)

	if req.GetBody != nil {
		clone.GetBody = func() (io.ReadCloser, error) {
			body, err := req.GetBody()
			if err != nil || !hasBody(body) {
				return body, err
			}

			return b.copy(body), nil
		}
	}

	return clone, b
}

// copy returns body with each read copied into b.
func (b *loggedBody) copy(body io.ReadCloser) io.ReadCloser {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.opened++

	return &copiedBody{ReadCloser: body, to: b, number: b.opened}
}

// add records that the reader of that number read p and returned err. A reader opened before the
// one being copied is ignored: net/http can still be reading the body of an earlier hop.
func (b *loggedBody) add(number int, p []byte, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if number < b.current {
		return
	}

	if number > b.current {
		b.current, b.data, b.size, b.ended = number, nil, 0, false
	}

	b.size += int64(len(p))
	b.ended = b.ended || err == io.EOF

	if b.limit == unlimited || b.size <= b.limit {
		b.data = append(b.data, p...)
	} else {
		b.data = nil
	}
}

// attrs returns the attribute key holding the body, or <key>_size, as logging.Content names it,
// holding the bytes read so far when the body is over the limit or was not read to its end. It
// returns none for a nil b and for an empty body.
func (b *loggedBody) attrs(key string) []slog.Attr {
	if b == nil {
		return nil
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	// A reader that knows the Content-Length may stop there without reading the io.EOF.
	whole := b.ended || b.declared > 0 && b.size == b.declared

	switch {
	case whole && b.size == 0:
		return nil
	case whole && (b.limit == unlimited || b.size <= b.limit):
		return []slog.Attr{logging.Content(key, b.mediaType, b.data)}
	default:
		return []slog.Attr{slog.Int64(key+"_size", b.size)}
	}
}

// A copiedBody is a body that copies what is read from it to a loggedBody. The lock of the
// loggedBody is not held during the read, so a blocked read delays neither Close nor the record.
type copiedBody struct {
	io.ReadCloser

	to     *loggedBody
	number int
}

func (c *copiedBody) Read(p []byte) (int, error) {
	n, err := c.ReadCloser.Read(p)
	c.to.add(c.number, p[:n], err)

	return n, err
}
