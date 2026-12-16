package workspace

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/xiantang/kustomize-ls/internal/document"
)

func TestCancelledScanDoesNotCacheResults(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "kustomization.yaml")
	if err := os.WriteFile(path, []byte("resources: []"), 0644); err != nil {
		t.Fatal(err)
	}
	ix := NewIndex(true)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	store := document.NewStore()
	if got := ix.KustomizationFilesContext(ctx, []string{root}, store); len(got) != 0 || len(ix.lists) != 0 {
		t.Fatalf("canceled scan returned %v and cached %v", got, ix.lists)
	}
	if got := ix.KustomizationFiles([]string{root}, store); len(got) != 1 || got[0] != path {
		t.Fatalf("subsequent scan got %v", got)
	}
}
