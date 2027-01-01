package crd

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
)

type schemaFileInfo struct {
	fs.FileInfo
	name string
}

func (f schemaFileInfo) Name() string { return f.name }

func TestWalkYAMLStopsAtLastAllowedMatch(t *testing.T) {
	root := t.TempDir()
	dir, err := os.Stat(root)
	if err != nil {
		t.Fatal(err)
	}
	sample := filepath.Join(root, "00000.txt")
	if err := os.WriteFile(sample, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := os.Stat(sample)
	if err != nil {
		t.Fatal(err)
	}
	generate := func(path string, visit fs.WalkDirFunc) error {
		if err := visit(path, fs.FileInfoToDirEntry(dir), nil); err != nil {
			t.Fatalf("root: %v", err)
		}
		for i := 1; i <= maxFiles; i++ {
			// Each nonmatch sorts immediately before its corresponding YAML file.
			for _, ext := range []string{"txt", "yaml"} {
				name := fmt.Sprintf("%05d.%s", i, ext)
				d := fs.FileInfoToDirEntry(schemaFileInfo{file, name})
				if err := visit(filepath.Join(path, name), d, nil); err != nil {
					if err != fs.SkipAll || i != maxFiles || ext != "yaml" {
						t.Fatalf("stopped at %s with %v", name, err)
					}
					return nil
				}
			}
		}
		t.Fatal("walk did not stop on the final allowed match")
		return nil
	}
	got := walkYAMLWith(t.Context(), root, nil, generate)
	if len(got) != maxFiles {
		t.Fatalf("got %d matches, want %d", len(got), maxFiles)
	}
	for i, path := range got {
		if want := filepath.Join(root, fmt.Sprintf("%05d.yaml", i+1)); path != want {
			t.Fatalf("match %d = %q, want %q", i+1, path, want)
		}
	}
}

func TestDiscoveryPermissionFailures(t *testing.T) {
	root := t.TempDir()
	locked := filepath.Join(root, "locked")
	if err := os.Mkdir(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "widget.yaml")
	content := []byte(fmt.Sprintf(cacheCRD, "Widget"))
	for _, p := range []string{path, filepath.Join(locked, "hidden.yaml")} {
		if err := os.WriteFile(p, content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("directory", func(t *testing.T) {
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
		if got := Expand(t.Context(), root, []string{"."}); !slices.Equal(got, []string{path}) {
			t.Fatalf("expected only %s, got %v", path, got)
		}
	})
	t.Run("regular file", func(t *testing.T) {
		if err := os.Chmod(path, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := os.ReadFile(path); err == nil {
			t.Skip("file permissions do not restrict this process")
		} else if !errors.Is(err, os.ErrPermission) {
			t.Fatal(err)
		}
		cache := NewCache()
		if defs := cache.load(t.Context(), path, nil); defs != nil || len(cache.entries) != 0 {
			t.Fatalf("unreadable file returned %v, cache = %v", defs, cache.entries)
		}
		if err := os.Chmod(path, 0o600); err != nil {
			t.Fatal(err)
		}
		if defs := cache.load(t.Context(), path, nil); len(defs) != 1 || defs[0].Kind != "Widget" {
			t.Fatalf("retry after restoring read access = %v", defs)
		}
	})
}

// Cancel the underlying context synchronously at a particular cancellation
// check so Done and Err agree throughout the operation.
type cancelAtCheck struct {
	context.Context
	cancel context.CancelFunc
	left   int32
}

func (c *cancelAtCheck) Err() error {
	if atomic.AddInt32(&c.left, -1) == 0 {
		c.cancel()
	}
	return c.Context.Err()
}

func TestExpandDiscardsFinalPatternOnCancellation(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "widget.yaml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	// One literal pattern: check before stat, then before returning the result.
	got := Expand(&cancelAtCheck{ctx, cancel, 2}, root, []string{"widget.yaml"})
	if ctx.Err() != context.Canceled || got != nil {
		t.Fatalf("cancellation = %v, files = %v", ctx.Err(), got)
	}
}

func TestParseDiscardsCompletedDocumentOnCancellation(t *testing.T) {
	content := fmt.Appendf(nil, cacheCRD, "Widget")
	content = fmt.Appendf(content, "---\n"+cacheCRD, "Gadget")
	if defs := Parse("types.yaml", content); len(defs) != 2 || defs[0].Kind != "Widget" || defs[1].Kind != "Gadget" {
		t.Fatalf("unexpected definitions before cancellation: %v", defs)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	// Entry, first decode, first version, then the next document boundary.
	got := parse(&cancelAtCheck{ctx, cancel, 4}, "types.yaml", content)
	if ctx.Err() != context.Canceled || got != nil {
		t.Fatalf("cancellation = %v, definitions = %v", ctx.Err(), got)
	}
}
