package securityctx_test

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"go.vipengele.org/commons/execctx"
	"go.vipengele.org/commons/securityctx"
)

// member is an application's own Principal, holding the scopes it was granted.
type member struct {
	id     string
	scopes []string
}

func (*member) Kind() securityctx.Kind { return securityctx.KindUser }

func (m *member) ID() string { return m.id }

func (m *member) HasClaim(_ context.Context, c securityctx.Claim) (bool, error) {
	return c.Type() == "scope" && slices.Contains(m.scopes, c.Value()), nil
}

func ExamplePrincipal() {
	_ = execctx.ExecuteUnitOfWork(context.Background(), func(ctx context.Context) error {
		ctx, err := securityctx.Establish(ctx, &member{id: "alice", scopes: []string{"jobs:read"}})
		if err != nil {
			return err
		}

		s, ok := securityctx.From(ctx)
		if !ok {
			return errors.New("no security context")
		}
		for _, scope := range []string{"jobs:read", "jobs:write"} {
			has, err := s.Principal().HasClaim(ctx, securityctx.ScopeClaim(scope))
			if err != nil {
				return err // cannot tell, which is not a refusal
			}
			fmt.Println(scope, has)
		}
		return nil
	})
	// Output:
	// jobs:read true
	// jobs:write false
}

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
