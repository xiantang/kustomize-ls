package workspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/xiantang/kustomize-ls/internal/document"
	"github.com/xiantang/kustomize-ls/internal/kustomize"
	"github.com/xiantang/kustomize-ls/internal/resolve"
)

func TestEdgesAndCycleThroughAlias(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"a/kustomization.yaml": "resources: [../b]",
		"b/kustomization.yaml": "resources: [pod.yaml, missing, ../c, ../alias]\npatches: [{path: ../a/kustomization.yaml}]",
		"b/pod.yaml":           "kind: Pod",
		"c/kustomization.yaml": "resources: [../b, ../a]",
	})
	if err := os.Symlink("a", filepath.Join(root, "alias")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	k := func(dir string) string { return filepath.Join(root, dir, "kustomization.yaml") }
	store := document.NewStore()
	got := Edges(k("b"), store)
	if len(got) != 2 || got[0].Target != k("c") || got[1].Target != k("alias") || got[1].Ref.Value != "../alias" {
		t.Fatalf("direct includes: %+v", got)
	}
	want := []string{k("a"), k("b"), k("alias")}
	if chain := CycleThrough(k("a"), k("b"), store); !slices.Equal(chain, want) {
		t.Errorf("shortest cycle = %v, want %v", chain, want)
	}
	store.Open(k("b"), 1, []byte("resources: [../c]"))
	want = []string{k("a"), k("b"), k("c"), k("a")}
	if chain := CycleThrough(k("a"), k("b"), store); !slices.Equal(chain, want) {
		t.Errorf("cycle after buffer edit = %v, want %v", chain, want)
	}
	store.Open(k("c"), 1, []byte("resources: [../b]"))
	if chain := CycleThrough(k("a"), k("b"), store); chain != nil {
		t.Errorf("cycle excluding a: %v", chain)
	}
}

func TestGraphSkipsUnreadableAndOversizedSources(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"large.yaml":             strings.Repeat(" ", 1<<20+1),
		"bad/kustomization.yaml": "resources: [",
		"Kustomization/child":    "",
		"gen.yaml":               generator("apps", "ns", [2]string{"apps/**", "env/"}),
	})
	store := document.NewStore()
	for _, ix := range []*Index{nil, NewIndex(true)} {
		for _, name := range []string{"missing.yaml", "large.yaml", "bad/kustomization.yaml", "Kustomization"} {
			if got := ix.Edges(filepath.Join(root, name), store); got != nil {
				t.Errorf("%s: unexpected edges %v", name, got)
			}
		}
	}
	var idx artifactIndex
	first := idx.scan(root, nil)
	writeFiles(t, root, map[string]string{"large.yaml": generator("new", "ns", [2]string{"new/**", "env/"})})
	second := idx.scan(root, first)
	if len(first.files) != 1 || len(second.files) != 2 {
		t.Fatalf("artifact candidates before/after shrinking: %d/%d", len(first.files), len(second.files))
	}
	for name, want := range map[string]string{"gen.yaml": "apps", "large.yaml": "new"} {
		if got := second.files[filepath.Join(root, name)].arts; len(got) != 1 || got[0].Name != want {
			t.Errorf("%s: artifacts = %+v", name, got)
		}
	}
}

func TestFluxSourceBoundaries(t *testing.T) {
	outside := t.TempDir()
	root := filepath.Join(outside, "repo")
	writeFiles(t, root, map[string]string{".git": "", "plain.yaml": "kind: Pod"})
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	file := filepath.Join(root, "flux.yaml")
	component := kustomize.Ref{Field: kustomize.FieldFluxComponents, Base: "apps"}
	for _, v := range []string{"", "/absolute", "../../outside", "../escape/new"} {
		if _, err := EntryPath(file, component, v); !errors.Is(err, resolve.ErrInvalid) {
			t.Errorf("component %q: %v", v, err)
		}
	}
	if p, err := EntryPath(file, component, ".."); err != nil || p != root {
		t.Errorf("component at root: %q, %v", p, err)
	}
	component.Base = "git@example.invalid:repo"
	if _, err := BaseDir(file, component); !errors.Is(err, resolve.ErrRemote) {
		t.Errorf("remote base: %v", err)
	}
	ref := kustomize.Ref{Field: kustomize.FieldFluxPath, Value: "plain.yaml"}
	if _, err := Resolve(file, ref, document.NewStore()); !errors.Is(err, resolve.ErrNotADir) {
		t.Errorf("file as Flux directory: %v", err)
	}
	if _, ok := FluxValue(file, component, root, outside); ok {
		t.Error("accepted component base outside source")
	}
	lone := filepath.Join(outside, "flux.yaml")
	if _, found := SourceRoot(lone); !found {
		if _, ok := FluxValue(lone, ref, root, root); ok {
			t.Error("mapped target without Git root")
		}
	}
	ref.Source = kustomize.SourceRef{Kind: "ExternalArtifact", Name: "unknown"}
	if _, ok := FluxValue(file, ref, root, root); ok {
		t.Error("mapped target through unknown artifact")
	}
}

func TestCanceledSourcesIgnoreCachedAndOpenFiles(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{"kustomization.yaml": "resources: []"})
	store, ix := document.NewStore(), NewIndex(true)
	roots := []string{root, filepath.Join(root, "missing")}
	if got := ix.KustomizationFiles(roots, store); len(got) != 1 {
		t.Fatalf("scan with missing root: %v", got)
	}
	store.Open(filepath.Join(root, "other/kustomization.yaml"), 1, nil)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, dirs := range [][]string{roots, nil} {
		if got := ix.SourceFiles(ctx, dirs, store); got != nil {
			t.Errorf("canceled scan returned %v", got)
		}
	}
}
