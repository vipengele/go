package openapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"go.vipengele.org/commons/logging"
	"go.vipengele.org/commons/securityctx"
	"go.vipengele.org/httpserver"
)

// server is what one built server serves. It never changes once built.
type server struct {
	matcher    *matcher
	operations map[*operation]*served
	authorizer Authorizer // nil refuses every request to a secured operation
	probes     http.Handler
	logger     *logging.Logger
	// bodyTimeout is what API.BodyTimeout was given, not above zero for the default.
	bodyTimeout time.Duration
}

// served is what serves one operation.
type served struct {
	checker     *checker
	endpoint    endpoint
	declaration *Declaration
}

// route decides what r is for: a health probe, or what match finds. What skips authentication and what
// serves the request both ask it, since a difference between the two opens a secured operation.
func (s *server) route(r *http.Request) (probe bool, found matched) {
	if path := r.URL.EscapedPath(); path == "/livez" || path == "/readyz" {
		return true, matched{}
	}
	return false, s.matcher.match(r.Method, r.URL)
}

// open reports whether r is served without credentials: only a probe or an open operation is.
func (s *server) open(r *http.Request) bool {
	probe, found := s.route(r)
	return probe || found.operation != nil && found.operation.open
}

// serve answers r, or returns the error that answers it. The caller is authorised before any of the
// body is read.
func (s *server) serve(w http.ResponseWriter, r *http.Request) error {
	probe, found := s.route(r)
	switch {
	case probe:
		s.probes.ServeHTTP(w, r)
		return nil
	case !found.declared:
		return &httpserver.Rejection{Status: http.StatusNotFound, Code: httpserver.CodeNotFound, Message: "not found"}
	case found.operation == nil:
		return &httpserver.Rejection{
			Status: http.StatusMethodNotAllowed, Code: httpserver.CodeMethodNotAllowed, Message: "method not allowed",
			Header: http.Header{"Allow": {strings.Join(found.allow, ", ")}},
		}
	}
	op := s.operations[found.operation]
	if !found.operation.open {
		if err := s.authorize(r.Context(), op.declaration); err != nil {
			return err
		}
	}

	// A copy, since the check replaces the body. A GET operation serves HEAD as GET, so that there is a
	// body to check, and the response to r then leaves it out.
	inner := r.WithContext(r.Context())
	inner.Method = op.declaration.Method
	if op.checker.answersJSON() {
		// A compressed response cannot be checked, so the handler does not see that the client takes one.
		inner.Header = r.Header.Clone()
		inner.Header.Del("Accept-Encoding")
	}
	if inner.Body != nil && inner.Body != http.NoBody {
		inner.Body = timedBody(w, r, inner.Body, s.bodyTimeout)
	}
	in, err := op.checker.request(inner, found.params)
	if err != nil {
		return err
	}
	out := op.checker.response(w, r)
	if err := op.endpoint(out, inner, in, op.declaration); err != nil {
		if unread := (*unreadableError)(nil); errors.As(err, &unread) {
			s.log(r.Context(), slog.LevelWarn, op.declaration, "openapi: request body refused by the handler's type",
				slog.String("cause", unread.cause))
		}
		if late := (*lateBodyError)(nil); errors.As(err, &late) {
			return lateRejection(err)
		}
		return err
	}
	err = out.finish()
	if refused := (*refusal)(nil); errors.As(err, &refused) {
		return s.fail(r.Context(), op.declaration, "openapi: response refused",
			slog.String("keyword", refused.keyword), slog.String("location", refused.location))
	}
	return err
}

// authorize asks the authorizer about the caller. Where either is missing, nobody is let in.
func (s *server) authorize(ctx context.Context, declared *Declaration) error {
	current, ok := securityctx.From(ctx)
	if s.authorizer == nil || !ok || current.Principal() == nil {
		return &httpserver.Rejection{
			Status: http.StatusUnauthorized, Code: httpserver.CodeUnauthenticated, Message: "authentication required",
		}
	}
	allowed, err := s.authorizer.Authorize(ctx, current.Principal(), declared)
	if err != nil {
		return s.fail(ctx, declared, "openapi: authorization not determined", slog.String("error", err.Error()))
	}
	if !allowed {
		return &httpserver.Rejection{Status: http.StatusForbidden, Code: httpserver.CodeUnauthorized, Message: "forbidden"}
	}
	return nil
}

// fail logs why a request to an operation is answered 500 and returns that answer. The answer carries
// no cause, which httpserver.Handler would log again.
func (s *server) fail(ctx context.Context, declared *Declaration, message string, attrs ...slog.Attr) error {
	s.log(ctx, slog.LevelError, declared, message, attrs...)
	return &httpserver.Rejection{
		Status: http.StatusInternalServerError, Code: httpserver.CodeInternal, Message: "internal server error",
	}
}

func (s *server) log(ctx context.Context, level slog.Level, declared *Declaration, message string, attrs ...slog.Attr) {
	s.logger.LogAttrs(ctx, level, message, append([]slog.Attr{
		slog.String("method", declared.Method),
		slog.String("path", declared.Path),
		slog.String("operation_id", declared.ID),
	}, attrs...)...)
}
