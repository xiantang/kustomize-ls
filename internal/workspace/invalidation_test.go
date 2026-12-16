package workspace

import (
	"testing"

	"github.com/xiantang/kustomize-ls/internal/document"
)

func TestInvalidateFilesIsolatesLateWalk(t *testing.T) {
	root := t.TempDir()
	ix := NewIndex(true)
	// Simulate the window between starting a walk and publishing its result.
	inFlight := ix.lists
	ix.InvalidateFiles()
	inFlight[root] = []string{root + "/kustomization.yaml"}
	if got := ix.KustomizationFiles([]string{root}, document.NewStore()); len(got) != 0 {
		t.Fatalf("late walk repopulated the active cache: %v", got)
	}
}
