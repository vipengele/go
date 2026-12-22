// Package memstore is an in-memory filestore.Store.
package memstore

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"sync"

	"go.vipengele.org/filestore"
)

type entry struct {
	content []byte
	version string
}

// Store holds files in memory. Every Put gives the file a new version, even when the content is
// unchanged. It is safe for concurrent use.
type Store struct {
	mu      sync.RWMutex
	files   map[string]entry
	counter uint64
}

var _ filestore.Store = (*Store)(nil)

// New returns an empty Store.
func New() *Store {
	return &Store{files: map[string]entry{}}
}

// Put stores a copy of content under name with a new version.
func (s *Store) Put(name string, content []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.counter++
	s.files[name] = entry{content: slices.Clone(content), version: strconv.FormatUint(s.counter, 10)}
}

// Delete removes name; an absent name is ignored.
func (s *Store) Delete(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.files, name)
}

// Read implements filestore.Store.
func (s *Store) Read(_ context.Context, name, ifVersion string) (filestore.File, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	e, ok := s.files[name]
	if !ok {
		return filestore.File{}, filestore.ErrNotFound
	}
	if ifVersion != "" && ifVersion == e.version {
		return filestore.File{}, filestore.ErrNotModified
	}
	return filestore.File{Name: name, Content: slices.Clone(e.content), Version: e.version}, nil
}

// List implements filestore.Store.
func (s *Store) List(_ context.Context, prefix string) ([]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	names := []string{}
	for name := range s.files {
		if strings.HasPrefix(name, prefix) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names, nil
}
