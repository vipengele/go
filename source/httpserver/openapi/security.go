package openapi

import (
	"maps"
	"slices"

	"github.com/getkin/kin-openapi/openapi3"
)

// security is what an operation asks of its caller.
type security struct {
	// open reports that the operation is served without credentials.
	open bool
	// alternatives lists the scopes of each security requirement. A caller with credentials needs
	// every scope of any one alternative, and an alternative without scopes asks for none.
	alternatives [][]string
}

// securityOf returns the security in effect for op: its own, or else that of doc. Only an absent or
// empty list opens the operation. An empty requirement in the list, `{}`, asks for credentials.
func securityOf(doc *openapi3.T, op *openapi3.Operation) security {
	requirements := requirementsOf(doc, op)
	result := security{open: len(requirements) == 0}
	for _, requirement := range requirements {
		scopes := slices.Concat(slices.Collect(maps.Values(requirement))...)
		slices.Sort(scopes)
		result.alternatives = append(result.alternatives, slices.Compact(scopes))
	}
	return result
}

// requirementsOf returns the security requirements in effect for op.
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
