// Package securityctx keeps the security context of a unit of work, the principal it runs as, in
// the context.Context that the work is handed.
//
// A Principal is a user, which User returns, or a service acting on its own behalf, which System
// returns. Establish returns a context holding a new security context running as a principal;
// From reads it back, and a context that holds none reads as having none. RunAs runs a function
// as another principal, and only from a system principal: work running as a user never switches
// identity.
//
// A security context fixes at creation its ID (32 lowercase hex digits from crypto/rand), the ID
// of the execution context it was established in, which must exist, the time, read from a
// clock.Clock, the place (the function, file and line of the code that called Establish or RunAs),
// its principal and its parent, the security context current when it was established. It travels
// as a context value, so it survives a new execution context, execctx.Isolated included.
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
