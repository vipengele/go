package securityctx_test

import (
	"context"
	"errors"
	"fmt"

	"go.vipengele.org/commons/execctx"
	"go.vipengele.org/commons/securityctx"
)

func Example() {
	_ = execctx.ExecuteUnitOfWork(context.Background(), func(ctx context.Context) error {
		ctx, err := securityctx.Establish(ctx, securityctx.System("billing"))
		if err != nil {
			return err
		}

		return securityctx.RunAs(ctx, securityctx.User("alice"), func(ctx context.Context) error {
			s, ok := securityctx.From(ctx)
			if !ok {
				return errors.New("no security context")
			}
			fmt.Println(s.Principal().Kind(), s.Principal().ID())

			parent, ok := s.Parent()
			if !ok {
				return errors.New("no parent security context")
			}
			fmt.Println("parent", parent.Principal().Kind(), parent.Principal().ID())
			return nil
		})
	})
	// Output:
	// user alice
	// parent system billing
}
