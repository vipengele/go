package execctx_test

import (
	"context"
	"fmt"

	"go.vipengele.org/commons/execctx"
)

// tenant returns the key of the "tenant" property; a function, since a package-level key is a
// global.
func tenant() execctx.Key[string] { return execctx.NewKey[string]("tenant") }

func Example() {
	_ = execctx.ExecuteIsolated(context.Background(), func(root context.Context) error {
		tenant().Set(root, "acme")

		return execctx.Execute(root, func(child context.Context) error {
			v, ok := tenant().Get(child)
			fmt.Println(v, ok)

			for _, a := range execctx.Attrs(child) {
				if a.Key == "tenant" {
					fmt.Println("attrs carry", a.Key, a.Value)
				}
			}
			return nil
		})
	})
	// Output:
	// acme true
	// attrs carry tenant acme
}
