package workspace

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/xiantang/kustomize-ls/internal/document"
)

type scanFileInfo struct {
	fs.FileInfo
	name string
}

func (f scanFileInfo) Name() string { return f.name }

func TestWalkStopsBeforeProcessingFirstExcessEntry(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{"first.yaml": ""})
	dir, err := os.Stat(root)
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.Stat(filepath.Join(root, "first.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	generate := func(path string, visit fs.WalkDirFunc) error {
		if err := visit(path, fs.FileInfoToDirEntry(dir), nil); err != nil {
			t.Fatalf("root: %v", err)
		}
		// The root counts as entry one. Stream nonmatches between YAML files.
		for entry := 2; entry <= maxEntries+1; entry++ {
			var name string
			switch entry {
			case 2:
				name = "first.yaml"
			case maxEntries:
				name = "last.yaml"
			case maxEntries + 1:
				name = "overflow.yaml"
			default:
				name = fmt.Sprintf("item-%06d.txt", entry)
			}
			d := fs.FileInfoToDirEntry(scanFileInfo{file, name})
			if err := visit(filepath.Join(path, name), d, nil); err != nil {
				if err != fs.SkipAll || entry != maxEntries+1 {
					t.Fatalf("stopped at entry %d with %v", entry, err)
				}
				return nil
			}
		}
		t.Fatal("walk continued past the entry limit")
		return nil
	}
	want := []string{filepath.Join(root, "first.yaml"), filepath.Join(root, "last.yaml")}
	if got := walkWith(t.Context(), root, generate); !slices.Equal(got, want) {
		t.Fatalf("bounded walk = %v, want %v", got, want)
	}
}

func TestWalkContinuesAfterUnreadableDirectory(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"locked/kustomization.yaml": "",
		"open/kustomization.yaml":   "",
	})
	locked := filepath.Join(root, "locked")
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(locked, 0o700); err != nil {
			t.Error(err)
		}
	})
	if _, err := os.ReadDir(locked); err == nil {
		t.Skip("directory permissions do not restrict this process")
	} else if !errors.Is(err, os.ErrPermission) {
		t.Fatal(err)
	}
	want := []string{filepath.Join(root, "open/kustomization.yaml")}
	if got := walk(t.Context(), root); !slices.Equal(got, want) {
		t.Fatalf("walk = %v, want %v", got, want)
	}
}

type cancelOnResolve struct {
	FS
	target string
	cancel context.CancelFunc
}

func (f cancelOnResolve) Kind(path string) document.Kind {
	kind := f.FS.Kind(path)
	if path == f.target && kind == document.KindFile {
		f.cancel()
	}
	return kind
}

func TestReferencesDiscardsMatchesOnCancellation(t *testing.T) {
	for _, separate := range []bool{false, true} {
		root := t.TempDir()
		target := filepath.Join(root, "pod.yaml")
		files := map[string]string{
			"pod.yaml":             "kind: Pod",
			"a/kustomization.yaml": "resources: [../pod.yaml, ../pod.yaml]",
		}
		if separate {
			files["a/kustomization.yaml"] = "resources: [../pod.yaml]"
			files["b/kustomization.yaml"] = "resources: [../pod.yaml]"
		}
		writeFiles(t, root, files)
		store := document.NewStore()
		roots := []string{root}
		if got := References(roots, target, store); len(got) != 2 {
			t.Fatalf("separate=%t: expected two matches, got %v", separate, got)
		}
		ctx, cancel := context.WithCancel(t.Context())
		fsys := cancelOnResolve{store, target, cancel}
		got := (*Index)(nil).ReferencesContext(ctx, roots, target, fsys)
		err := ctx.Err()
		cancel()
		if err != context.Canceled || got != nil {
			t.Fatalf("separate=%t: cancellation = %v, matches = %v", separate, err, got)
		}
	}
}

func TestRootsPreservesOuterSearchWithParentSegments(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"base/pod.yaml":               "kind: Pod",
		"base/kustomization.yaml":     "resources: [pod.yaml]",
		"overlays/kustomization.yaml": "resources: [../base/pod.yaml]",
	})
	target := filepath.Join(root, "base/pod.yaml")
	// The outer root sorts after base in its original spelling.
	outer := filepath.Join(root, "overlays") + string(filepath.Separator) + ".."
	roots := Roots([]string{filepath.Dir(target), outer}, target)
	got := References(roots, target, document.NewStore())
	if len(got) != 2 || got[0].Kustomization != filepath.Join(root, "base/kustomization.yaml") ||
		got[1].Kustomization != filepath.Join(root, "overlays/kustomization.yaml") {
		t.Fatalf("expected one reference from each directory, got %v", got)
	}
}
