// Package document holds the server's view of editor buffers and converts
// LSP positions to byte offsets.
package document

import (
	"os"
	"path/filepath"
	"sort"
	"sync"
)

// Document is an immutable snapshot of an open editor buffer.
type Document struct {
	Path    string
	Version int32
	Session uint64 // stable across edits, changes on each Open
	Content []byte
}

// Store tracks open editor buffers keyed by cleaned filesystem path. It is
// safe for concurrent use. Open buffers take priority over disk contents.
//
// Notifications may be handled concurrently and out of order, so Update
// ignores versions older than the one already stored.
type Store struct {
	mu          sync.RWMutex
	docs        map[string]Document
	nextSession uint64
}

// NewStore returns an empty store.
func NewStore() *Store {
	return &Store{docs: make(map[string]Document)}
}

// Open records a newly opened buffer, replacing any previous state.
func (s *Store) Open(path string, version int32, content []byte) {
	path = filepath.Clean(path)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextSession++
	s.docs[path] = Document{Path: path, Version: version, Session: s.nextSession, Content: clone(content)}
}

// Update replaces a buffer's content if version is not older than the stored
// one. It reports whether the update was applied. Updating a path that is not
// open opens it.
func (s *Store) Update(path string, version int32, content []byte) bool {
	path = filepath.Clean(path)
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.docs[path]
	if ok && version < cur.Version {
		return false
	}
	if !ok {
		s.nextSession++
		cur.Session = s.nextSession
	}
	cur.Path, cur.Version, cur.Content = path, version, clone(content)
	s.docs[path] = cur
	return true
}

// Close forgets a buffer; reads fall back to disk.
func (s *Store) Close(path string) {
	path = filepath.Clean(path)
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.docs, path)
}

// Get returns the open buffer for path, if any. The returned Content must not
// be modified.
func (s *Store) Get(path string) (Document, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	d, ok := s.docs[filepath.Clean(path)]
	return d, ok
}

// Paths returns the paths of all open buffers, sorted.
func (s *Store) Paths() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	paths := make([]string, 0, len(s.docs))
	for p := range s.docs {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	return paths
}

// ReadFile returns the open buffer's content for path, or the file on disk.
func (s *Store) ReadFile(path string) ([]byte, error) {
	if d, ok := s.Get(path); ok {
		return d.Content, nil
	}
	return os.ReadFile(path)
}

// Kind describes what exists at a path.
type Kind int

const (
	KindNone Kind = iota
	KindFile
	KindDir
)

// Kind reports whether path is an open buffer or regular file (KindFile), a
// directory (KindDir), or neither. Symlinks are followed.
func (s *Store) Kind(path string) Kind {
	if _, ok := s.Get(path); ok {
		return KindFile
	}
	fi, err := os.Stat(path)
	switch {
	case err != nil:
		return KindNone
	case fi.IsDir():
		return KindDir
	case fi.Mode().IsRegular():
		return KindFile
	default:
		return KindNone
	}
}

func clone(b []byte) []byte {
	return append([]byte(nil), b...)
}
