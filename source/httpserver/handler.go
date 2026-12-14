package httpserver

import (
	"errors"
	"log/slog"
	"net/http"
)

// Handler returns an http.Handler that calls fn and answers the error it returns through Reject:
//
//   - a *Rejection, as it is;
//   - a *RequestError, as the Rejection its Rejection method returns;
//   - an *http.MaxBytesError, as a 413 CodeBodyTooLarge;
//   - any other error, as a 500 CodeInternal with the message "internal server error", its text
//     logged and never rendered.
//
// Each is found with errors.As, so a wrapped one counts. When fn has already sent part of the
// response, its status, a byte of its body, a flush or a hijack, the error is logged and nothing
// more is written: the response cannot be corrected. A nil error writes nothing. The logger is the
// one of the server the request came through; a request that did not come through a server Build
// built logs nowhere.
func Handler(fn func(w http.ResponseWriter, r *http.Request) error) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rw := &recoverWriter{ResponseWriter: w}
		err := fn(rw, r)
		if err == nil {
			return
		}
		logger := errorChainFrom(r.Context()).logger
		if rw.written {
			logger.Error("http handler error after the response began",
				slog.String("method", r.Method),
				slog.String("path", cleanPath(r.URL.Path)),
				slog.String("error", err.Error()),
			)
			return
		}
		Reject(w, r, rejectionOf(err, r, logger))
	})
}

// rejectionOf returns the Rejection err is answered with, logging the text of an error that names
// none.
func rejectionOf(err error, r *http.Request, logger *slog.Logger) *Rejection {
	var rej *Rejection
	if errors.As(err, &rej) && rej != nil {
		return rej
	}
	var reqErr *RequestError
	if errors.As(err, &reqErr) && reqErr != nil {
		return reqErr.Rejection()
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
	logger.Error("http handler error",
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
