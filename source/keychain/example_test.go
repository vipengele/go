package keychain_test

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.vipengele.org/keychain"
)

// The example has no output to check, so `go test` compiles it and does not run it: it would write to
// the login keychain.
func ExampleNew() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	store, err := keychain.New()
	if err != nil {
		fmt.Println(err)

		return
	}

	if err := store.Set(ctx, "example-tool", "api-token", "s3cret"); err != nil {
		fmt.Println(err)

		return
	}

	token, err := store.Get(ctx, "example-tool", "api-token")
	if errors.Is(err, keychain.ErrNotFound) {
		fmt.Println("log in first")

		return
	}

	if err != nil {
		fmt.Println(err)

		return
	}

	fmt.Println(len(token))
}
