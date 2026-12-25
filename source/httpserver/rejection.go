package httpserver

import (
	"log/slog"
	"maps"
	"net/http"
	"runtime/debug"
	"slices"
	"strconv"
)

// Rejection is a request the server refuses: the status and code it is answered with, a message a
// client may read, the errors of single fields, the cause and the headers the protocol requires on
// the response.
//
// Status and Code are independent: the raiser sets both and the kit derives neither. Err is the
// cause, for logs, and never reaches a response body. Header holds the headers the raiser requires,
// WWW-Authenticate on a 401 say, which Reject sets over every handler's, unless the final status
// is a 3xx, which gets none of it: a redirect's Location comes from the ErrorHandler that answers
// it. Content-Type, Content-Length and Transfer-Encoding there are ignored. Message, and the Message
// of each of Errors, is shown to the client. Errors is written by ProblemDetails and not by the
// built-in envelope handler.
type Rejection struct {
	Status  int
	Code    Code
	Message string
	Err     error
	Header  http.Header
	Errors  []FieldError
}

// FieldError is what is wrong with one value of a request. In is where the value is: "path",
// "query", "header", "cookie" or "body". Path is a parameter's name, or the JSON Pointer of a value
// in the body, the empty one being the whole body. Message is shown to the client.
type FieldError struct {
	In      string `json:"in"`
	Path    string `json:"path"`
	Message string `json:"message"`
}

// Error returns the status, the code and the message, and the cause when there is one. It leaves
// Errors out, since their messages may quote what the client sent.
func (r *Rejection) Error() string {
	s := strconv.Itoa(r.Status) + " " + string(r.Code) + ": " + r.Message
	if r.Err != nil {
		s += ": " + r.Err.Error()
	}
	return s
}

// Unwrap returns the cause.
func (r *Rejection) Unwrap() error { return r.Err }

// clone returns a copy of r whose Header and Errors share no storage with r's.
func (r *Rejection) clone() *Rejection {
	c := *r
	c.Header = r.Header.Clone()
	c.Errors = slices.Clone(r.Errors)
	return &c
}

// Reject answers rej through the error handler chain of the server the request came through, or,
// for a request that did not come through a server Build built, through the built-in envelope
// handler alone, logging nowhere. A nil rej is a 500 CodeInternal.
//
// The handlers are tried in order, and the first whose Handles returns true fills a Response with
// Handle. Each is given its own copy of rej. Reject then writes the response: the handler's
// headers over those already on w, "Cache-Control: no-store" and "X-Content-Type-Options: nosniff",
// and, unless the status is a 3xx,
// rej.Header over both, so no handler drops or replaces a header the raiser requires. A status the
// handler leaves unset is rej.Status; one outside 200–599 is logged and replaced by rej.Status,
// and by 500 when that is outside 200–599 too. A panic in a handler other than the built-in one
// is logged with its stack and the rejection answered by the built-in handler.
func Reject(w http.ResponseWriter, r *http.Request, rej *Rejection) {
	if rej == nil {
		rej = &Rejection{Status: http.StatusInternalServerError, Code: CodeInternal, Message: "internal server error"}
	}
	c := errorChainFrom(r.Context())
	required := requiredHeaders(rej.Header)
	resp := c.answer(r, rej)

	status := resp.status
	switch {
	case status == 0:
		status = rej.Status
	case !answerable(status):
		c.logger.ErrorContext(r.Context(), "http error handler set an invalid status",
			slog.Int("status", status),
			slog.String("code", string(rej.Code)),
		)
		status = rej.Status
	}
	if !answerable(status) {
		status = http.StatusInternalServerError
	}

	h := w.Header()
	h.Del("Content-Type")
	for k, v := range resp.header {
		h[http.CanonicalHeaderKey(k)] = slices.Clone(v)
	}
	h.Del("Content-Length")
	h.Del("Transfer-Encoding")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	if status < 300 || status > 399 {
		maps.Copy(h, required)
	}
	if resp.hasBody {
		h.Set("Content-Type", resp.contentType)
		h.Set("Content-Length", strconv.Itoa(len(resp.body)))
	}
	w.WriteHeader(status)
	if resp.hasBody {
		// nosemgrep: go.lang.security.audit.xss.no-direct-write-to-responsewriter.no-direct-write-to-responsewriter -- the body and its Content-Type are the error handler's
		_, _ = w.Write(resp.body)
	}
}

// answer returns the Response of the first handler that handles rej. The last handler is the
// built-in one, which handles every rejection, so one always does.
func (c *errorChain) answer(r *http.Request, rej *Rejection) *Response {
	for _, eh := range c.handlers {
		if _, builtin := eh.(envelopeHandler); builtin {
			break
		}
		resp, handled, ok := c.try(eh, r, rej)
		if !ok {
			break
		}
		if handled {
			return resp
		}
	}
	resp := &Response{}
	envelopeHandler{}.Handle(r, rej.clone(), resp)
	return resp
}

// try runs Handles and, when it returns true, Handle of eh with copies of rej. ok is false when
// either panics; the panic is logged.
func (c *errorChain) try(eh ErrorHandler, r *http.Request, rej *Rejection) (resp *Response, handled, ok bool) {
	defer func() {
		if v := recover(); v != nil {
			c.logger.ErrorContext(r.Context(), "http error handler panic",
				slog.String("code", string(rej.Code)),
				slog.Any("panic", v),
				slog.String("stack", string(debug.Stack())),
			)
			resp, handled, ok = nil, false, false
		}
	}()
	if !eh.Handles(r, rej.clone()) {
		return nil, false, true
	}
	resp = &Response{}
	eh.Handle(r, rej.clone(), resp)
	return resp, true, true
}

// answerable reports whether status may be the final status of a rejection's response.
func answerable(status int) bool {
	return status >= 200 && status <= 599
}

// requiredHeaders returns the headers of h a rejection requires on its response, keyed
// canonically, without Content-Type, Content-Length and Transfer-Encoding.
func requiredHeaders(h http.Header) http.Header {
	out := make(http.Header, len(h))
	for k, v := range h {
		k = http.CanonicalHeaderKey(k)
		switch k {
		case "Content-Type", "Content-Length", "Transfer-Encoding":
			continue
		}
		out[k] = slices.Clone(v)
	}
	return out
}
