package workspace

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/xiantang/kustomize-ls/internal/document"
	"github.com/xiantang/kustomize-ls/internal/kustomize"
)

// Index caches workspace scans and kustomization parses between queries.
//
//   - The list of kustomization files under each root is kept until
//     InvalidateFiles is called. Use caching only when the client reports
//     file creation and deletion (workspace/didChangeWatchedFiles). Without
//     that, NewIndex(false) rescans on every query.
//   - Parses of files on disk are reused while the file's size and
//     modification time are unchanged, so edits made outside the editor are
//     always seen.
//   - Open editor buffers are never cached; they are parsed from the
//     current buffer content.
//
// A nil *Index is valid and caches nothing.
type Index struct {
	cacheLists bool

	mu     sync.Mutex
	lists  map[string][]string // root -> kustomization files on disk
	parsed map[string]parseEntry
}

type parseEntry struct {
	size    int64
	modTime time.Time
	content []byte
	file    *kustomize.File
	err     error
}

// NewIndex returns an index. cacheLists enables caching of directory scans,
// which is only safe when InvalidateFiles is called on file creation and
// deletion.
func NewIndex(cacheLists bool) *Index {
	return &Index{cacheLists: cacheLists, lists: map[string][]string{}, parsed: map[string]parseEntry{}}
}

// InvalidateFiles forgets cached directory scans, e.g. after files were
// created or deleted.
func (ix *Index) InvalidateFiles() {
	if ix == nil {
		return
	}
	ix.mu.Lock()
	defer ix.mu.Unlock()
	// An in-flight walk must only populate the map it started with.
	if ix.cacheLists {
		ix.lists = make(map[string][]string)
	}
}

// scan returns the kustomization files under root, from cache if enabled.
func (ix *Index) scan(ctx context.Context, root string) []string {
	if ix == nil || !ix.cacheLists {
		return walk(ctx, root)
	}
	ix.mu.Lock()
	lists := ix.lists
	files, ok := lists[root]
	ix.mu.Unlock()
	if ok {
		return files
	}
	files = walk(ctx, root)
	if ctx.Err() != nil {
		return nil
	}
	ix.mu.Lock()
	lists[root] = files
	ix.mu.Unlock()
	return files
}

// buffers is implemented by document.Store: access to open buffers.
type buffers interface {
	Get(path string) (document.Document, bool)
}

// load returns the content and parse of a kustomization file, preferring an
// open buffer, and reusing a cached parse of an unchanged file on disk.
func (ix *Index) load(path string, fsys FS) ([]byte, *kustomize.File, error) {
	if b, ok := fsys.(buffers); ok {
		if d, open := b.Get(path); open {
			f, err := kustomize.ParseAny(path, d.Content)
			return d.Content, f, err
		}
	}
	if ix == nil {
		if fi, e := os.Stat(path); e == nil && !kustomize.IsKustomizationFile(path) && (!fi.Mode().IsRegular() || fi.Size() > 1<<20) {
			return nil, nil, nil
		}
		content, err := fsys.ReadFile(path)
		if err != nil {
			return nil, nil, err
		}
		f, err := kustomize.ParseAny(path, content)
		return content, f, err
	}

	fi, err := os.Stat(path)
	if err != nil {
		return nil, nil, err
	}
	if !kustomize.IsKustomizationFile(path) && (!fi.Mode().IsRegular() || fi.Size() > 1<<20) {
		return nil, nil, nil
	}
	key := filepath.Clean(path)
	ix.mu.Lock()
	e, ok := ix.parsed[key]
	ix.mu.Unlock()
	if ok && e.size == fi.Size() && e.modTime.Equal(fi.ModTime()) {
		return e.content, e.file, e.err
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	f, perr := kustomize.ParseAny(path, content)
	ix.mu.Lock()
	if f == nil {
		content = nil
	}
	ix.parsed[key] = parseEntry{size: fi.Size(), modTime: fi.ModTime(), content: content, file: f, err: perr}
	ix.mu.Unlock()
	return content, f, perr
}
