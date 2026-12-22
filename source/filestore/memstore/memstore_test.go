package memstore_test

import (
	"testing"

	"go.vipengele.org/filestore"
	"go.vipengele.org/filestore/memstore"
	"go.vipengele.org/filestore/storetest"
)

func TestStore(t *testing.T) {
	storetest.Run(t, func(*testing.T) (filestore.Store, storetest.Writer) {
		s := memstore.New()
		return s, s
	})
}

func TestContentIsCopied(t *testing.T) {
	s := memstore.New()
	in := []byte("abc")
	s.Put("a", in)
	in[0] = 'x'
	f, err := s.Read(t.Context(), "a", "")
	if err != nil {
		t.Fatal(err)
	}
	f.Content[1] = 'y'
	g, _ := s.Read(t.Context(), "a", "")
	if string(g.Content) != "abc" {
		t.Fatalf("stored content mutated: %q", g.Content)
	}
}
