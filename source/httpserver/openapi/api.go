package openapi

import (
	"context"
	"net/http"
	"slices"
	"time"

	"go.vipengele.org/commons/logging"
	"go.vipengele.org/httpserver"
	"go.vipengele.org/httpserver/health"
)

// API is a set of OpenAPI documents and the handlers of their operations. Give it to httpserver.New
// itself: Build configures the server through ConfigureServer. Served in any other way, such as behind
// middleware or in an http.ServeMux, it answers every request 500.
//
// Its methods that register return the API, so that they chain. They must not be called while a
// server is being built. A server already built keeps the handlers it was built with.
type API struct {
	documents  [][]byte
	operations []Operation
	catchAll   endpoint
	health     *health.Health
	authorizer Authorizer
	unbounded  bool // whether the schemas of a request may leave a length open
	// bodyTimeout bounds the arrival of a request body; see BodyTimeout.
	bodyTimeout time.Duration
}

// Controller groups the operations of one part of an API.
type Controller interface {
	Operations() Operations
}

// New returns the API of the documents, each the bytes of one OpenAPI 3.1 document as JSON. It reads
// none of them: whatever is wrong with the documents or the handlers fails Build, in one
// *ProblemsError that errors.As finds and that lists every problem.
func New(documents ...[]byte) *API {
	return &API{documents: documents}
}

// Controller registers the operations of c.
func (a *API) Controller(c Controller) *API {
	return a.Handle(c.Operations()...)
}

// Handle registers operations without a Controller.
func (a *API) Handle(operations ...Operation) *API {
	a.operations = append(a.operations, operations...)
	return a
}

// CatchAll has handler serve every declared operation that has no handler of its own. Those
// operations keep the security, the request check and the response check the document gives them. A
// nil handler serves none of them.
func (a *API) CatchAll(handler Handler[any, any]) *API {
	a.catchAll = typed(handler)
	return a
}

// Health has h answer the probes /livez and /readyz, which are open whatever the documents say.
// Without it they are answered with no checks registered. The /status of h is not served.
func (a *API) Health(h *health.Health) *API {
	a.health = h
	return a
}

// Authorizer has authorizer decide which callers may run the secured operations. Without it, or on a
// server without an authenticator, those operations answer every request 401, and Build logs a Warn.
func (a *API) Authorizer(authorizer Authorizer) *API {
	a.authorizer = authorizer
	return a
}

// AllowUnboundedSchemas has Build accept documents whose requests can hold strings, arrays or names for
// patternProperties of any length. Each schema that allows one is otherwise a ProblemUnboundedSchema. Only the
// limits of the server on the header and the body then bound them.
func (a *API) AllowUnboundedSchemas() *API {
	a.unbounded = true
	return a
}

// BodyTimeout sets how long the body of a request to an operation may take to arrive, counted from when
// the server or the handler first reads it. A body that takes longer is a 408 with the code
// request_timeout. For that body it takes the place of the server's Read timeout, so it may be longer, and
// the server's Write timeout counts from the end of the body.
// A d of zero or less keeps the default: DefaultBodyTimeout, or the Read timeout where that is shorter.
func (a *API) BodyTimeout(d time.Duration) *API {
	a.bodyTimeout = d
	return a
}

// ServeHTTP answers every request 500: only the handler ConfigureServer returns serves the operations.
func (a *API) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	logging.Default().ErrorContext(r.Context(),
		"openapi: request refused: the API is not configured; give it to httpserver.New itself, not a wrapper of it")
	httpserver.Reject(w, r, nil)
}

// ConfigureServer implements httpserver.ServerConfigurer. The error is a *ProblemsError listing every
// problem of the documents, their schemas and the handlers together.
func (a *API) ConfigureServer(ctx context.Context, info httpserver.ServerInfo) (httpserver.HandlerConfig, error) {
	operations, known, problems := load(ctx, a.documents)
	checkers, invalid := compile(operations)
	problems = append(problems, invalid...)
	if !a.unbounded {
		problems = append(problems, unbounded(operations)...)
	}
	endpoints, unmatched := a.endpoints(operations, known)
	problems = append(problems, unmatched...)
	if len(problems) > 0 {
		return httpserver.HandlerConfig{}, &ProblemsError{Problems: problems}
	}

	matcher, err := newMatcher(operations)
	if err != nil {
		return httpserver.HandlerConfig{}, err
	}
	probes := a.health
	if probes == nil {
		probes = health.New()
	}
	s := &server{matcher: matcher, operations: map[*operation]*served{}, probes: probes.Handler(), logger: info.Logger,
		bodyTimeout: a.bodyTimeout}
	if info.Authenticated {
		s.authorizer = a.authorizer
	}
	secured := func(op *operation) bool { return !op.open }
	if s.authorizer == nil && slices.ContainsFunc(operations, secured) {
		s.logger.WarnContext(ctx, "openapi: every request to a secured operation is answered 401: "+
			"the server needs an authenticator and an authorizer")
	}
	for _, op := range operations {
		s.operations[op] = &served{checker: checkers[op], endpoint: endpoints[op], declaration: declarationOf(op)}
	}
	return httpserver.HandlerConfig{
		Handler:         httpserver.Handler(s.serve),
		Unauthenticated: s.open,
		ErrorHandlers:   []httpserver.ErrorHandler{httpserver.ProblemDetails()},
	}, nil
}

// endpoints pairs each operation with its handler, or else with the one of CatchAll, and reports the
// operations and handlers left over. known is what load returns.
func (a *API) endpoints(operations []*operation, known map[string]bool) (map[*operation]endpoint, []Problem) {
	var problems []Problem
	handlers := map[string]endpoint{}
	for _, op := range a.operations {
		key := operationKey(op.method, op.path)
		if _, registered := handlers[key]; registered {
			problems = append(problems, Problem{
				Kind: ProblemDuplicateHandler, Document: -1, Message: key + " has more than one handler",
			})
			continue
		}
		handlers[key] = op.endpoint
		if op.endpoint == nil {
			problems = append(problems, Problem{
				Kind: ProblemMissingHandler, Document: -1, Message: key + " has a nil handler",
			})
		}
		if known != nil && !known[key] {
			problems = append(problems, Problem{
				Kind: ProblemUnknownOperation, Document: -1, Message: key + " has a handler and no document declares it",
			})
		}
	}

	endpoints := map[*operation]endpoint{}
	for _, op := range operations {
		key := operationKey(op.method, op.template.path)
		handler, registered := handlers[key]
		if !registered {
			handler = a.catchAll
		}
		endpoints[op] = handler
		if handler == nil && !registered {
			problems = append(problems, Problem{
				Kind: ProblemMissingHandler, Document: op.document, Pointer: op.pointer, Message: key + " has no handler",
			})
		}
	}
	return endpoints, problems
}
