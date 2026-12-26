package openapi

import (
	"context"

	"github.com/getkin/kin-openapi/openapi3"

	"go.vipengele.org/commons/securityctx"
)

// Authorizer decides whether an authenticated caller may run an operation. The application writes it: of
// the security a document declares, the server itself reads only whether there is any.
type Authorizer interface {
	// Authorize reports whether caller may run operation. It is asked before the parameters and the body
	// are read. False is answered 403. An error means that it cannot be told, which is logged and
	// answered 500.
	//
	// caller is the value the server's authenticator returned, so it can say which kind of credential it
	// came with. operation.Security holds what the document declares: meeting every scheme and scope of
	// any one of its elements is enough. An element that names a scheme without scopes still asks for
	// that scheme. Every request shares operation, so it must not be changed. Authorize may be called
	// concurrently.
	Authorize(ctx context.Context, caller securityctx.Principal, operation *Declaration) (bool, error)
}

// requirementsOf returns the security requirements in effect for op: its own, or else those of doc. Only an
// absent or empty list opens the operation. An empty requirement in the list, `{}`, asks for credentials.
func requirementsOf(doc *openapi3.T, op *openapi3.Operation) openapi3.SecurityRequirements {
	if op.Security != nil {
		return *op.Security
	}
	return doc.Security
}

// queryCredentials returns the names of the query parameters in which a caller of op may send a credential.
// A document declares them as security schemes and not as parameters. Every scheme named exists, since the
// loader refuses a document in which one does not.
func queryCredentials(doc *openapi3.T, op *openapi3.Operation) map[string]bool {
	names := map[string]bool{}
	for _, requirement := range requirementsOf(doc, op) {
		for name := range requirement {
			if scheme := doc.Components.SecuritySchemes[name].Value; scheme.Type == "apiKey" && scheme.In == openapi3.ParameterInQuery {
				names[scheme.Name] = true
			}
		}
	}
	return names
}
