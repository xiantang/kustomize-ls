package crd

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestExpandDiscoveryPatterns(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	for _, name := range []string{"a1.yaml", "a2.yaml", "a10.yaml", "b1.yaml", "a[.yaml"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	a1, a2 := filepath.Join(dir, "a1.yaml"), filepath.Join(dir, "a2.yaml")
	for _, tc := range []struct {
		base     string
		patterns []string
		want     []string
	}{
		{"", []string{" ", "b1.yaml", " ~/a2.yaml ", "~/a1.yaml", a2}, []string{a2, a1}},
		{dir, []string{"[!b][12].yaml"}, []string{a1, a2}},
		{dir, []string{"a?.yaml"}, []string{a1, a2, filepath.Join(dir, "a[.yaml")}},
		{dir, []string{"a[.yaml"}, []string{filepath.Join(dir, "a[.yaml")}},
		{dir, []string{"missing/*.yaml", "[z-a]*.yaml", "a2.yaml"}, []string{a2}},
	} {
		if got := Expand(t.Context(), tc.base, tc.patterns); !slices.Equal(got, tc.want) {
			t.Errorf("Expand(%q) = %q, want %q", tc.patterns, got, tc.want)
		}
	}
}

const cacheCRD = `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
spec: {group: example.com, version: v1, names: {kind: %s}}
`

type unreadableBuffer struct{ path string }

func (b unreadableBuffer) IsOpen(path string) bool       { return path == b.path }
func (unreadableBuffer) ReadFile(string) ([]byte, error) { return nil, fs.ErrPermission }

func TestCacheFileChangesAndReadErrors(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "crd.yaml")
	cache := NewCache()
	files := []string{dir, filepath.Join(dir, "missing.yaml"), path}
	load := func(kind string) *Definition {
		t.Helper()
		reg := cache.Registry(t.Context(), files, nil)
		def := reg.Lookup("example.com/v1", kind)
		if reg.Len() != 1 || def == nil || def.Path != path {
			t.Fatalf("expected only %s from %s, got %+v", kind, path, reg)
		}
		return def
	}
	write := func(kind string, stamp time.Time) {
		t.Helper()
		if err := os.WriteFile(path, []byte(fmt.Sprintf(cacheCRD, kind)), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	stamp := time.Unix(1700000000, 0)
	write("Widget", stamp)
	first := load("Widget")
	if load("Widget") != first {
		t.Fatal("unchanged file was reparsed")
	}
	write("Gadget", stamp.Add(time.Minute)) // Same size, new modification time.
	load("Gadget")
	write("Tool", stamp.Add(time.Minute)) // Same modification time, new size.
	tool := load("Tool")
	if reg := cache.Registry(t.Context(), files, unreadableBuffer{path}); reg == nil || reg.Len() != 0 {
		t.Fatal("unreadable open buffer should mask the disk definition")
	}
	if load("Tool") != tool {
		t.Fatal("buffer read failure displaced the disk cache")
	}
}

func TestFileLoadingCancellation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "crd.yaml")
	if err := os.WriteFile(path, []byte(fmt.Sprintf(cacheCRD, "Widget")), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got := walkYAML(ctx, dir, nil); got != nil {
		t.Errorf("canceled walk returned %v", got)
	}
	cache := NewCache()
	if defs := cache.load(ctx, path, nil); defs != nil || len(cache.entries) != 0 {
		t.Fatal("canceled load returned or cached definitions")
	}
	if reg := cache.Registry(t.Context(), []string{path}, nil); reg.Lookup("example.com/v1", "Widget") == nil {
		t.Fatal("retry after cancellation failed")
	}
	ctx, cancel = context.WithCancel(t.Context())
	defer cancel()
	buf := &cancelingBuffers{cancel: cancel}
	if reg := cache.Registry(ctx, []string{path}, buf); reg != nil || buf.reads != 1 {
		t.Fatal("expected cancellation during the final buffer read to discard the registry")
	}
}
