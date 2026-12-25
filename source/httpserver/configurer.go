package httpserver

import (
	"context"
	"fmt"
	"net/http"
	"slices"

	"go.vipengele.org/commons/logging"
)

// ServerConfigurer is implemented by a handler given to New that configures the server serving it.
// Build calls ConfigureServer once per call, with its own context, after every other check has
// passed and the authenticator factory has returned, and serves the Handler of the HandlerConfig
// in place of the handler given to New. It does not ask that Handler for the interface again. An
// error fails the Build, which wraps it, and a panic propagates out of Build. One handler may be
// built into several servers, so what ConfigureServer learns of a server belongs in the
// HandlerConfig it returns, not in the handler.
//
// Build looks for the method by a type assertion on the handler given to New, so a wrapper that
// does not forward it, such as middleware around the handler, hides it: the server then serves the
// wrapper as any other handler, and UnauthenticatedPaths decides which requests skip
// authentication.
//
// Once Build finds ConfigureServer on a wrapper, the wrapper's own ServeHTTP is never called: the
// server serves the returned Handler. A wrapper that forwards the method must therefore also wrap
// that Handler in its middleware, or a check in its ServeHTTP runs for no request:
//
//	config, err := w.inner.ConfigureServer(ctx, info)
//	if err != nil {
//		return config, err
//	}
//	config.Handler = middleware(config.Handler)
//	return config, nil
//
// Embedding a concrete ServerConfigurer promotes the method and has the same effect: the embedding
// type's ServeHTTP is never called unless its own ConfigureServer wraps the Handler this way.
type ServerConfigurer interface {
	http.Handler
	ConfigureServer(ctx context.Context, info ServerInfo) (HandlerConfig, error)
}

// ServerInfo describes the server being built to a ServerConfigurer.
type ServerInfo struct {
	// Authenticated reports whether the server has an authenticator.
	Authenticated bool
	// Logger is the server's logger: that of Builder.Logger, or else of the Host given to
	// Builder.HostedBy. It is never nil: without either it discards.
	Logger *logging.Logger
}

// HandlerConfig is what a ServerConfigurer has one server serve, and how.
type HandlerConfig struct {
	// Handler is what the server serves, behind the middleware Build installs. A nil Handler fails
	// Build with an error matching ErrNilHandler.
	Handler http.Handler

	// Unauthenticated reports whether a request skips authentication. When it is set it alone
	// decides: the UnauthenticatedPaths of the Builder and of the authenticator's Binding are
	// ignored on that server: when it authenticates and some are listed, Build logs a Warn naming
	// them and succeeds. Nil leaves them in charge.
	//
	// It must match requests exactly as Handler routes them, and return false when unsure. Handler
	// matches the request again when it serves it, and a predicate that matches differently opens
	// a secured route: the request reaches it with no security context. The canonical-path rule of
	// UnauthenticatedPaths does not apply, so a path with an escape such as "%2F" or with ".."
	// elements reaches the predicate as the client sent it.
	//
	// It is given the request as RequireAuth has it, before the body limit applies. It must not
	// read the body or change the request, and must be safe for concurrent use. Credentials sent
	// with a request it opens are not looked at. It is not called on a server with no
	// authenticator, nor for a request answered ahead of RequireAuth. A panic in it reaches
	// Recover, so the request is refused with a 500.
	Unauthenticated func(*http.Request) bool

	// ErrorHandlers are added to the error handler chain, as Builder.ErrorHandler does. On an order
	// tie they are tried after the Builder's and ahead of the authenticator's. A nil entry fails
	// Build.
	ErrorHandlers []ErrorHandler
}

// configure returns what the server info describes serves for h: the HandlerConfig h returns when it
// is a ServerConfigurer, and h itself otherwise.
func configure(ctx context.Context, h http.Handler, info ServerInfo) (HandlerConfig, error) {
	configurer, ok := h.(ServerConfigurer)
	if !ok {
		return HandlerConfig{Handler: h}, nil
	}
	config, err := configurer.ConfigureServer(ctx, info)
	if err != nil {
		return HandlerConfig{}, fmt.Errorf("httpserver: configure server: %w", err)
	}
	if config.Handler == nil {
		return HandlerConfig{}, fmt.Errorf("%w returned by ConfigureServer", ErrNilHandler)
	}
	if slices.Contains(config.ErrorHandlers, nil) {
		return HandlerConfig{}, errNilErrorHandler
	}
	return config, nil
}
