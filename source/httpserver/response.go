package httpserver

import (
	"net/http"
	"slices"
)

// Response is what an ErrorHandler fills in place of the real http.ResponseWriter: a status, the
// headers and at most one body. Nothing is sent until Handle returns; Reject then writes it, as
// Reject describes. The zero Response is ready to use.
type Response struct {
	status      int
	header      http.Header
	contentType string
	body        []byte
	hasBody     bool
}

// Status sets the status of the response. Without it, or with a status outside 200–599, the
// response carries the rejection's status.
func (r *Response) Status(code int) { r.status = code }

// Header returns the headers of the response, which Reject sets over those already on the
// writer. Content-Length and Transfer-Encoding set here are ignored: Reject derives them from the
// body.
func (r *Response) Header() http.Header {
	if r.header == nil {
		r.header = make(http.Header)
	}
	return r.header
}

// Body sets the body of the response and its Content-Type, which replaces one set through
// Header. A later call replaces both. body is copied.
func (r *Response) Body(contentType string, body []byte) {
	r.contentType = contentType
	r.body = slices.Clone(body)
	r.hasBody = true
}
