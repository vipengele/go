// Package storetest is the conformance suite every filestore.Store passes.
package storetest

import (
	"errors"
	"slices"
	"testing"

	"go.vipengele.org/filestore"
)

// Writer changes the files a Store holds, which the Store interface itself does not.
type Writer interface {
	Put(name string, content []byte)
	Delete(name string)
}

// Run runs the conformance cases against a fresh store from newStore for each case.
func Run(t *testing.T, newStore func(t *testing.T) (filestore.Store, Writer)) {
	t.Helper()

	t.Run("not found", func(t *testing.T) {
		s, _ := newStore(t)
		if _, err := s.Read(t.Context(), "missing", ""); !errors.Is(err, filestore.ErrNotFound) {
			t.Fatalf("err = %v, want ErrNotFound", err)
		}
	})

	t.Run("version changes with content", func(t *testing.T) {
		s, w := newStore(t)
		w.Put("a", []byte("one"))
		first := mustRead(t, s, "a", "")
		if string(first.Content) != "one" || first.Name != "a" || first.Version == "" {
			t.Fatalf("file = %+v", first)
		}
		w.Put("a", []byte("two"))
		second := mustRead(t, s, "a", "")
		if string(second.Content) != "two" || second.Version == first.Version {
			t.Fatalf("file = %+v after %+v", second, first)
		}
	})

	t.Run("conditional read", func(t *testing.T) {
		s, w := newStore(t)
		w.Put("a", []byte("one"))
		f := mustRead(t, s, "a", "")
		if _, err := s.Read(t.Context(), "a", f.Version); !errors.Is(err, filestore.ErrNotModified) {
			t.Fatalf("err = %v, want ErrNotModified", err)
		}
		w.Put("a", []byte("two"))
		g := mustRead(t, s, "a", f.Version)
		if string(g.Content) != "two" {
			t.Fatalf("content = %q", g.Content)
		}
	})

	t.Run("list by prefix", func(t *testing.T) {
		s, w := newStore(t)
		for _, n := range []string{"b/2", "a/2", "b/1", "a/1", "c"} {
			w.Put(n, []byte("x"))
		}
		assertList(t, s, "b/", []string{"b/1", "b/2"})
		assertList(t, s, "", []string{"a/1", "a/2", "b/1", "b/2", "c"})
		assertList(t, s, "z", []string{})
	})

	t.Run("deleted name", func(t *testing.T) {
		s, w := newStore(t)
		w.Put("a", []byte("x"))
		w.Put("b", []byte("x"))
		w.Delete("a")
		if _, err := s.Read(t.Context(), "a", ""); !errors.Is(err, filestore.ErrNotFound) {
			t.Fatalf("err = %v, want ErrNotFound", err)
		}
		assertList(t, s, "", []string{"b"})
	})

	t.Run("awkward names round-trip", func(t *testing.T) {
		s, w := newStore(t)
		names := []string{"a b", "dir/sub/file", "é/日本語 ñ"}
		for _, n := range names {
			w.Put(n, []byte(n))
		}
		for _, n := range names {
			if f := mustRead(t, s, n, ""); string(f.Content) != n || f.Name != n {
				t.Fatalf("file = %+v, want name and content %q", f, n)
			}
		}
		sorted := slices.Sorted(slices.Values(names))
		assertList(t, s, "", sorted)
	})
}

func mustRead(t *testing.T, s filestore.Store, name, ifVersion string) filestore.File {
	t.Helper()
	f, err := s.Read(t.Context(), name, ifVersion)
	if err != nil {
		t.Fatalf("Read(%q, %q): %v", name, ifVersion, err)
	}
	return f
}

func assertList(t *testing.T, s filestore.Store, prefix string, want []string) {
	t.Helper()
	got, err := s.List(t.Context(), prefix)
	if err != nil {
		t.Fatalf("List(%q): %v", prefix, err)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("List(%q) = %q, want %q", prefix, got, want)
	}
}
