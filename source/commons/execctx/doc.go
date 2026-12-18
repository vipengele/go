// Package execctx keeps the execution context of a unit of work, such as a request, a command or
// a daemon's start, in the context.Context that the work is handed.
//
// An execution context is a node in a hierarchy, as a span is. Entry returns a context holding a
// child of the node the given context holds, or a root when it holds none; Isolated returns one
// holding a root while keeping the given context's cancellation, deadline and values. Execute and
// ExecuteIsolated start a node, run a function under it and close it. EntryRemote starts the node
// of work received from another service under a Remote parent holding the ID that service sent,
// so the chain of a request is root, Remote parent, request.
//
// A node fixes at creation its ID (32 lowercase hex digits from crypto/rand), its entry point (the
// function, file and line of the code that started it), the time it started, read from a
// clock.Clock, its service name and its parent. A root takes its service name from WithServiceName
// and every node below it reads the same name through ServiceName. The ID and the service name
// cross a service boundary, in the headers IDHeader (X-Correlation-Id) and ServiceNameHeader
// (X-Service-Name); nothing else does.
//
//	func main() {
//		err := execctx.ExecuteIsolated(context.Background(), run)
//		// ...
//	}
//
//	func handle(ctx context.Context) {
//		ctx, done := execctx.Entry(ctx)
//		defer done()
//		// ...
//	}
//
// A context that holds no node reads as having none: ID returns "" and nothing panics.
//
// The package uses the standard library and go.vipengele.org/commons/clock only.
package execctx
