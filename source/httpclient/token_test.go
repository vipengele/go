package httpclient

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestMemoryTokenStoreStartsEmpty(t *testing.T) {
	_, ok, err := NewMemoryTokenStore().Load(context.Background())
	if err != nil || ok {
		t.Fatalf("Load = ok %v, err %v; want empty", ok, err)
	}
}

func TestMemoryTokenStoreReturnsWhatWasSaved(t *testing.T) {
	s := NewMemoryTokenStore()
	want := Token{AccessToken: "abc", Expiry: time.Unix(100, 0)}

	if err := s.Save(context.Background(), want); err != nil {
		t.Fatal(err)
	}

	got, ok, err := s.Load(context.Background())
	if err != nil || !ok || got != want {
		t.Fatalf("Load = %+v, %v, %v; want %+v", got, ok, err, want)
	}
}

func TestMemoryTokenStoreIsSafeForConcurrentUse(t *testing.T) {
	s := NewMemoryTokenStore()

	var wg sync.WaitGroup

	for range 20 {
		wg.Add(2)

		go func() {
			defer wg.Done()

			_ = s.Save(context.Background(), Token{AccessToken: "x"})
		}()

		go func() {
			defer wg.Done()

			_, _, _ = s.Load(context.Background())
		}()
	}

	wg.Wait()
}
