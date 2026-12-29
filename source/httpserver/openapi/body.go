package openapi

import (
	"errors"
	"io"
	"net/http"
	"os"
	"time"

	"go.vipengele.org/httpserver"
)

// DefaultBodyTimeout is how long the body of a request may take to arrive unless API.BodyTimeout says
// otherwise.
const DefaultBodyTimeout = 30 * time.Second

// CodeRequestTimeout is the code of the 408 that answers a request whose body does not arrive in time.
const CodeRequestTimeout httpserver.Code = "request_timeout"

// bodyTimeout returns how long a body may take to arrive on srv, which may be nil, when set is what
// API.BodyTimeout was given. The default never loosens a shorter Read timeout of srv.
func bodyTimeout(set time.Duration, srv *http.Server) time.Duration {
	switch {
	case set > 0:
		return set
	case srv != nil && srv.ReadTimeout > 0:
		return min(srv.ReadTimeout, DefaultBodyTimeout)
	}
	return DefaultBodyTimeout
}

// lateBodyError is the error of reading a body that did not arrive in time.
type lateBodyError struct{ error }

func (e *lateBodyError) Unwrap() error { return e.error }

func lateRejection(err error) *httpserver.Rejection {
	return &httpserver.Rejection{
		Status: http.StatusRequestTimeout, Code: CodeRequestTimeout,
		Message: "request body did not arrive in time", Err: err,
	}
}

// timed is a request body that has to arrive within limit of its first read. The write deadline of the
// server runs from the end of the header, so a body that takes long would leave no time to answer: it is
// moved past the limit before the first read, and the Write timeout counts anew from the end of the body.
type timed struct {
	io.ReadCloser
	controller *http.ResponseController
	limit      time.Duration
	write      time.Duration // the Write timeout of the server, 0 for none
	started    bool
}

func timedBody(w http.ResponseWriter, r *http.Request, body io.ReadCloser, set time.Duration) *timed {
	srv, _ := r.Context().Value(http.ServerContextKey).(*http.Server)
	b := &timed{ReadCloser: body, controller: http.NewResponseController(w), limit: bodyTimeout(set, srv)}
	if srv != nil {
		b.write = srv.WriteTimeout
	}
	return b
}

// A writer of no connection has no deadline to set, so the errors of setting one are dropped.
func (b *timed) Read(p []byte) (int, error) {
	if !b.started {
		b.started = true
		b.answerWithin(b.limit)
		// net/http clears this deadline once the body is read to its end, so it does not cancel the
		// context of a handler that runs on.
		_ = b.controller.SetReadDeadline(time.Now().Add(b.limit))
	}
	n, err := b.ReadCloser.Read(p)
	switch {
	case errors.Is(err, io.EOF):
		b.answerWithin(0)
	case errors.Is(err, os.ErrDeadlineExceeded):
		err = &lateBodyError{err}
	}
	return n, err
}

// answerWithin moves the write deadline to the Write timeout after wait.
func (b *timed) answerWithin(wait time.Duration) {
	if b.write > 0 {
		_ = b.controller.SetWriteDeadline(time.Now().Add(wait + b.write))
	}
}
