package openapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"go.vipengele.org/commons/logging"
	"go.vipengele.org/commons/securityctx"
	"go.vipengele.org/httpserver"
)

// server is what one built server serves. It never changes once built.
type server struct {
	matcher    *matcher
	operations map[*operation]*served
	probes     http.Handler
	logger     *logging.Logger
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
	return probe || found.operation != nil && found.operation.security.open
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
	if !found.operation.security.open {
		if err := s.authorize(r.Context(), found.operation.security.alternatives, op.declaration); err != nil {
			return err
		}
	}

	// A copy, since the check replaces the body. A GET operation serves HEAD as GET, so that there is a
	// body to check, and the response to r then leaves it out.
	inner := r.WithContext(r.Context())
	inner.Method = op.declaration.Method
	in, err := op.checker.request(inner, found.params)
	if err != nil {
		return err
	}
	out := op.checker.response(w, r)
	if err := op.endpoint(out, inner, in, op.declaration); err != nil {
		return err
	}
	err = out.finish()
	if refused := (*refusal)(nil); errors.As(err, &refused) {
		return s.fail(r.Context(), op.declaration, "openapi: response refused",
			slog.String("keyword", refused.keyword), slog.String("location", refused.location))
	}
	return err
}

// authorize asks the Principal for the scopes: all of any one alternative. It grants nothing when the
// context names no Principal or when the Principal cannot tell.
func (s *server) authorize(ctx context.Context, alternatives [][]string, declared *Declaration) error {
	current, ok := securityctx.From(ctx)
	if !ok || current.Principal() == nil {
		// A log record written under a security context names its Principal, so none can be written under
		// one that has no Principal.
		return s.fail(securityctx.Detach(ctx), declared, "openapi: secured operation reached without a principal")
	}
	for _, scopes := range alternatives {
		granted := true
		for _, scope := range scopes {
			has, err := current.Principal().HasClaim(ctx, securityctx.ScopeClaim(scope))
			if err != nil {
				return s.fail(ctx, declared, "openapi: scope not determined",
					slog.String("scope", scope), slog.String("error", err.Error()))
			}
			if !has {
				granted = false
				break
			}
		}
		if granted {
			return nil
		}
	}
	return &httpserver.Rejection{
		Status: http.StatusForbidden, Code: httpserver.CodeUnauthorized, Message: "insufficient scope",
	}
}

// fail logs why a request to an operation is answered 500 and returns that answer. The answer carries
// no cause, which httpserver.Handler would log again.
func (s *server) fail(ctx context.Context, declared *Declaration, message string, attrs ...slog.Attr) error {
	s.logger.LogAttrs(ctx, slog.LevelError, message, append([]slog.Attr{
		slog.String("method", declared.Method),
		slog.String("path", declared.Path),
		slog.String("operation_id", declared.ID),
	}, attrs...)...)
	return &httpserver.Rejection{
		Status: http.StatusInternalServerError, Code: httpserver.CodeInternal, Message: "internal server error",
	}
}
