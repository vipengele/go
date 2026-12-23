// Package execctx keeps the execution context of a unit of work, such as a request, a command or
// a daemon's start, in the context.Context that the work is handed.
//
// An execution context is a node in a hierarchy, as a span is. Start creates the root of the
// process once, and ExecuteRoot runs a function under a child of it. Child returns a context
// holding a child of the node the given context holds, and Execute runs a function under one.
//
// A Correlation ID names one operation across every service that takes part in it. NewUnitOfWork
// and ExecuteUnitOfWork start a node with a new Correlation ID, and Child and Execute start one with
// the ID of the node the given context holds. The root has none, so work that is no operation, such
// as a daemon's runner, has none either. An operation starts only where one of these functions says
// so: a Child of the root holds no Correlation ID, and work that serves many operations starts a
// unit of work for each.
//
// ContinueFrom starts the unit of work of something received from another service: it holds the
// Correlation ID that service sent, under a Remote parent holding the ID of that service's node, so
// the chain of a request is root, Remote parent, request.
//
// A node fixes at creation its ID (32 lowercase hex digits from crypto/rand), its entry point (the
// function, file and line of the code that started it), the time it started, read from a
// clock.Clock, its Correlation ID, its service name and its parent. Any node takes a service name from
// WithServiceName, and ServiceName reads the nearest. The Correlation ID, the node's ID and the
// service name cross a service boundary, in the headers CorrelationIDHeader (X-Correlation-Id),
// UpstreamIDHeader (X-Upstream-Id) and UpstreamServiceHeader (X-Upstream-Service); nothing else
// does. A received value is a label and never decides access.
//
//	func main() {
//		if err := execctx.Start(nil, execctx.WithServiceName("billing")); err != nil {
//			// ...
//		}
//		err := execctx.ExecuteRoot(context.Background(), run)
//		// ...
//	}
//
//	func handle(ctx context.Context) {
//		ctx, done := execctx.NewUnitOfWork(ctx)
//		defer done()
//		// ...
//	}
//
// A context that holds no node reads as having none: ID returns "" and nothing panics.
//
// The package uses the standard library and go.vipengele.org/commons/clock only.
package execctx
