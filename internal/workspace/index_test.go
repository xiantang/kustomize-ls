package workspace

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/xiantang/kustomize-ls/internal/document"
)

func TestIndexCachesScansUntilInvalidated(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "a", "kustomization.yaml"), "resources: [../base]\n")
	write(t, filepath.Join(root, "base", "kustomization.yaml"), "")
	store := document.NewStore()
	base := filepath.Join(root, "base", "kustomization.yaml")

	ix := NewIndex(true)
	if n := len(ix.References([]string{root}, base, store)); n != 1 {
		t.Fatalf("refs = %d", n)
	}
	// A new kustomization appears on disk: the cached scan does not see it…
	write(t, filepath.Join(root, "b", "kustomization.yaml"), "resources: [../base]\n")
	if n := len(ix.References([]string{root}, base, store)); n != 1 {
		t.Fatalf("cached refs = %d, want 1", n)
	}
	// …until the client reports the change.
	ix.InvalidateFiles()
	if n := len(ix.References([]string{root}, base, store)); n != 2 {
		t.Fatalf("after invalidate refs = %d, want 2", n)
	}

	// Without list caching, every query rescans.
	nc := NewIndex(false)
	write(t, filepath.Join(root, "c", "kustomization.yaml"), "resources: [../base]\n")
	if n := len(nc.References([]string{root}, base, store)); n != 3 {
		t.Fatalf("uncached refs = %d, want 3", n)
	}

	// An open buffer that exists only in the editor is always included.
	store.Open(filepath.Join(root, "d", "kustomization.yaml"), 1, []byte("resources: [../base]\n"))
	if n := len(ix.References([]string{root}, base, store)); n != 3 { // a, b (cached scan) + d (buffer)
		t.Fatalf("with buffer refs = %d, want 3", n)
	}
}

func TestIndexReparsesChangedFiles(t *testing.T) {
	root := t.TempDir()
	k := filepath.Join(root, "a", "kustomization.yaml")
	write(t, k, "resources: [../base]\n")
	write(t, filepath.Join(root, "base", "kustomization.yaml"), "")
	write(t, filepath.Join(root, "other", "kustomization.yaml"), "")
	store := document.NewStore()
	ix := NewIndex(true)

	if n := len(ix.References([]string{root}, filepath.Join(root, "base", "kustomization.yaml"), store)); n != 1 {
		t.Fatalf("refs = %d", n)
	}
	// Edited outside the editor (same size, new mtime): the parse is redone.
	write(t, k, "resources: [../other]\n")
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(k, future, future); err != nil {
		t.Fatal(err)
	}
	if n := len(ix.References([]string{root}, filepath.Join(root, "base", "kustomization.yaml"), store)); n != 0 {
		t.Fatalf("stale parse used: refs = %d", n)
	}
	if n := len(ix.References([]string{root}, filepath.Join(root, "other", "kustomization.yaml"), store)); n != 1 {
		t.Fatalf("new parse missing: refs = %d", n)
	}

	// An open buffer overrides the cached disk parse.
	store.Open(k, 1, []byte("resources: [../base]\n"))
	if n := len(ix.References([]string{root}, filepath.Join(root, "base", "kustomization.yaml"), store)); n != 1 {
		t.Fatalf("buffer ignored: refs = %d", n)
	}
}

func TestNilIndex(t *testing.T) {
	var ix *Index
	ix.InvalidateFiles() // must not panic
	root := t.TempDir()
	write(t, filepath.Join(root, "kustomization.yaml"), "")
	if got := ix.KustomizationFiles([]string{root}, document.NewStore()); len(got) != 1 {
		t.Fatalf("got %v", got)
	}
}
