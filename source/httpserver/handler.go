package httpserver

import (
	"errors"
	"log/slog"
	"maps"
	"net/http"

	"go.vipengele.org/commons/logging"
)

// Handler returns an http.Handler that calls fn and answers the error it returns through Reject:
//
//   - a *Rejection, as it is;
//   - a *RequestError, as the Rejection its Rejection method returns;
//   - an *http.MaxBytesError, as a 413 CodeBodyTooLarge;
//   - any other error, as a 500 CodeInternal with the message "internal server error", its text
//     logged and never rendered.
//
// Each is found with errors.As, so a wrapped one counts. A Rejection with an Err has that Err logged
// when its own Status is a 5xx or outside 200-599, since Reject never renders it; the decision is the
// Status the raiser set, whatever status an ErrorHandler then answers it with. The
// headers fn set are discarded when the error answers the request, so a cookie or Content-Encoding meant for fn's own response never
// reaches the error response; the headers the request carried in on the writer, set by outer
// middleware, stay. When fn has already sent part of the response, its status, a byte of its body,
// a flush or a hijack, the error is logged and nothing more is written: the response cannot be
// corrected. A flush whose error matches http.ErrNotSupported counts as having sent nothing, so a
// caller's own ResponseWriter that sends the status before the writer below it refuses the flush
// returns an error whose method ResponseBegun() bool returns true; Recover, RequireAuth and Log go by
// the same rule. A nil error writes nothing. The logger is the one of the server the request came
// through; a request that did not come through a server Build built logs nowhere.
func Handler(fn func(w http.ResponseWriter, r *http.Request) error) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		before := w.Header().Clone()
		rw := &recoverWriter{ResponseWriter: w}
		err := fn(rw, r)
		if err == nil {
			return
		}
		logger := errorChainFrom(r.Context()).logger
		if rw.written {
			logger.ErrorContext(r.Context(), "http handler error after the response began",
				slog.String("method", r.Method),
				slog.String("path", cleanPath(r.URL.Path)),
				slog.String("error", err.Error()),
			)
			return
		}
		clear(w.Header())
		maps.Copy(w.Header(), before)
		Reject(w, r, rejectionOf(err, r, logger))
	})
}

// rejectionOf returns the Rejection err is answered with, logging the text of an error that names
// none and the Err of a Rejection that does, when its own Status is a 5xx or outside 200-599.
func rejectionOf(err error, r *http.Request, logger *logging.Logger) *Rejection {
	var rej *Rejection
	if errors.As(err, &rej) && rej != nil {
		logServerCause(rej, r, logger)
		return rej
	}
	var reqErr *RequestError
	if errors.As(err, &reqErr) && reqErr != nil {
		rej = reqErr.Rejection()
		logServerCause(rej, r, logger)
		return rej
	}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return &Rejection{
			Status:  http.StatusRequestEntityTooLarge,
			Code:    CodeBodyTooLarge,
			Message: "request body is too large",
			Err:     err,
		}
	}
	logger.ErrorContext(r.Context(), "http handler error",
		slog.String("method", r.Method),
		slog.String("path", cleanPath(r.URL.Path)),
		slog.String("error", err.Error()),
	)
	return &Rejection{
		Status:  http.StatusInternalServerError,
		Code:    CodeInternal,
		Message: "internal server error",
		Err:     err,
	}
}

// logServerCause logs the Err of a rej whose own Status is a 5xx or outside 200-599, the cause Reject
// never renders. The Status an ErrorHandler answers with does not change the decision.
func logServerCause(rej *Rejection, r *http.Request, logger *logging.Logger) {
	if rej.Err == nil || (answerable(rej.Status) && rej.Status < http.StatusInternalServerError) {
		return
	}
	logger.ErrorContext(r.Context(), "http handler error",
		slog.String("method", r.Method),
		slog.String("path", cleanPath(r.URL.Path)),
		slog.String("code", string(rej.Code)),
		slog.String("error", rej.Err.Error()),
	)
}
