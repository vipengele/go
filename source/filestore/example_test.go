package filestore_test

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.vipengele.org/commons/logging"
	"go.vipengele.org/filestore"
	"go.vipengele.org/filestore/memstore"
)

func ExampleCache() {
	ctx := context.Background()
	store := memstore.New()
	store.Put("callers.json", []byte(`["billing"]`))

	cache := filestore.New(store, filestore.Config{Interval: time.Minute},
		filestore.WithLogger(logging.Discard()))
	cache.Register("callers.json", func(_ context.Context, f filestore.File) error {
		if len(f.Content) == 0 {
			return errors.New("empty callers document")
		}
		return nil
	})
	if err := cache.Load(ctx); err != nil {
		fmt.Println(err)
		return
	}

	f, _ := cache.Get("callers.json")
	fmt.Println(string(f.Content))

	// A service then keeps the files current until it stops:
	//
	//	go func() { _ = cache.Run(ctx) }()

	// Output:
	// ["billing"]
}
