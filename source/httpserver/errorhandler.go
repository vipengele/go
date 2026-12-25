package httpserver

import (
	"cmp"
	"context"
	"math"
	"net/http"
	"slices"

	"go.vipengele.org/commons/logging"
)

// Code is the machine-readable code of a Rejection, the "code" an error body carries.
type Code string

// The codes the kit raises, and CodeNotFound and CodeMethodNotAllowed, which the kit never raises
// and which are for handlers. Each string is the wire value a client sees; the Go name and the
// string differ where HTTP's own naming does: CodeUnauthenticated, a 401, is "unauthorized", and
// CodeUnauthorized, a 403, is "forbidden".
const (
	CodeInternal             Code = "internal_error"
	CodeHostNotAllowed       Code = "misdirected_request"
	CodeOriginNotAllowed     Code = "forbidden_origin"
	CodeUnauthenticated      Code = "unauthorized"
	CodeUnauthorized         Code = "forbidden"
	CodeBodyTooLarge         Code = "body_too_large"
	CodeBadRequest           Code = "bad_request"
	CodeUnsupportedMediaType Code = "unsupported_media_type"
	CodeNotFound             Code = "not_found"
	CodeMethodNotAllowed     Code = "method_not_allowed"
)

// The orders of the error handlers the kit and its conventions place. A handler with a lower
// order is tried first.
const (
	// OrderAuthenticator is the order an authenticator's handlers use, ahead of the service's own
	// at order 0. It is a convention: nothing enforces it.
	OrderAuthenticator = -100
	// OrderProblemDetails is the order of ProblemDetails.
	OrderProblemDetails = 1000
	// OrderDefault is the order of the built-in envelope handler, which is tried after every
	// other handler, one of the same order included.
	OrderDefault = math.MaxInt
)

// ErrorHandler answers rejections. Order places it in the chain, lower first, handlers of equal
// order in the order they were registered. Handles reports whether it answers the rejection, and
// may decide on the request, its Accept header or method say; a handler that returns false passes
// the rejection to the next. Handle fills resp, which Reject then writes.
//
// Both are given a copy of the rejection, so a change a handler makes to it, to its Header or to its
// Errors is seen by no other handler and not by Reject. A panic in either is logged and the rejection is
// answered by the built-in envelope handler.
type ErrorHandler interface {
	Order() int
	Handles(r *http.Request, rej *Rejection) bool
	Handle(r *http.Request, rej *Rejection, resp *Response)
}

// errorChain is the chain Reject runs and the logger it logs to.
type errorChain struct {
	handlers []ErrorHandler
	logger   *logging.Logger
}

type errorChainKey struct{}

// newErrorChain returns the chain of handlers sorted by order, ties kept in the order given,
// followed by the built-in envelope handler. A nil logger discards.
func newErrorChain(handlers []ErrorHandler, logger *logging.Logger) *errorChain {
	sorted := slices.Clone(handlers)
	slices.SortStableFunc(sorted, func(a, b ErrorHandler) int { return cmp.Compare(a.Order(), b.Order()) })
	if logger == nil {
		logger = logging.Discard()
	}
	return &errorChain{handlers: append(sorted, envelopeHandler{}), logger: logger}
}

// withErrorChain returns middleware that stores c in the request context, where Reject finds it.
func withErrorChain(c *errorChain) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), errorChainKey{}, c)))
		})
	}
}

// errorChainFrom returns the chain stored in ctx, or one of only the built-in handler that logs
// nowhere.
func errorChainFrom(ctx context.Context) *errorChain {
	if c, ok := ctx.Value(errorChainKey{}).(*errorChain); ok {
		return c
	}
	return newErrorChain(nil, nil)
}
