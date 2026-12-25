// Package securityctx keeps the security context of a unit of work, the principal it runs as, in
// the context.Context that the work is handed.
//
// A Principal is an interface naming a user or a service acting on its own behalf, and answering
// whether that identity has a Claim, a type and a value (ScopeClaim makes a scope). User and System
// return one with no claims; an application may implement its own. An error from HasClaim means
// the answer cannot be told, which is not a refusal. Validate refuses a nil Principal and one that
// names no valid user or service (ADR-0066).
//
// Establish returns a context holding a new security context running as a principal; From reads it
// back, and a context that holds none reads as having none. Detach returns a context that keeps
// every value of another but its security context.
//
// RunAs is the only guarded switch of principal: it runs a function as another principal and
// refuses unless the current principal is a system principal. Establish is unrestricted: it
// establishes any principal over any security context, including over a user's. It belongs where
// work is authenticated, such as an authenticated request or a job whose delivery was verified, and
// whoever calls it is a trust boundary. The start of a process authenticates nothing, so an entry
// point establishes no security context (ADR-0057).
//
// A security context fixes at creation its ID (32 lowercase hex digits from crypto/rand), the ID
// of the execution context it was established in, which must exist, the time, read from a
// clock.Clock, the place (the function, file and line of the code that called Establish or RunAs),
// its principal and its parent, the security context current when it was established. It travels
// as a context value, so it survives a new execution context, execctx.ExecuteRoot's included.
//
//	func handle(ctx context.Context, user string) error {
//		ctx, err := securityctx.Establish(ctx, securityctx.User(user))
//		if err != nil {
//			return err
//		}
//		// ...
//	}
//
// Attrs writes the group "security_context" (id, principal_kind, principal_id) for a log record.
//
// The package uses the standard library, go.vipengele.org/commons/clock and
// go.vipengele.org/commons/execctx only.
package securityctx
