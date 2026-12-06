package workspace

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/xiantang/kustomize-ls/internal/document"
)

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func rels(t *testing.T, root string, paths []string) []string {
	t.Helper()
	out := make([]string, len(paths))
	for i, p := range paths {
		r, err := filepath.Rel(root, p)
		if err != nil {
			t.Fatal(err)
		}
		out[i] = filepath.ToSlash(r)
	}
	return out
}

func TestKustomizationFiles(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "base", "kustomization.yaml"), "")
	write(t, filepath.Join(root, "a", "kustomization.yml"), "")
	write(t, filepath.Join(root, "b", "Kustomization"), "")
	write(t, filepath.Join(root, "b", "deployment.yaml"), "")
	write(t, filepath.Join(root, ".git", "kustomization.yaml"), "")
	write(t, filepath.Join(root, ".hidden", "kustomization.yaml"), "")
	write(t, filepath.Join(root, "node_modules", "x", "kustomization.yaml"), "")
	write(t, filepath.Join(root, "vendor", "kustomization.yaml"), "")
	// A directory symlink loop must not hang the scan (WalkDir doesn't follow it).
	if err := os.Symlink(root, filepath.Join(root, "loop")); err != nil {
		t.Fatal(err)
	}

	store := document.NewStore()
	unsaved := filepath.Join(root, "new", "kustomization.yaml") // not on disk
	store.Open(unsaved, 1, nil)
	store.Open(filepath.Join(root, "base", "kustomization.yaml"), 1, nil) // dedup

	got := rels(t, root, KustomizationFiles([]string{root}, store))
	want := []string{"a/kustomization.yml", "b/Kustomization", "base/kustomization.yaml", "new/kustomization.yaml"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestReferences(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "base", "kustomization.yaml"), "resources:\n  - deployment.yaml\n")
	write(t, filepath.Join(root, "base", "deployment.yaml"), "")
	write(t, filepath.Join(root, "overlays", "dev", "kustomization.yaml"),
		"resources:\n  - ../../base\npatches:\n  - path: ../../base/deployment.yaml\n")
	write(t, filepath.Join(root, "overlays", "prod", "kustomization.yaml"), "resources: [../../base/]\n")
	write(t, filepath.Join(root, "overlays", "broken", "kustomization.yaml"), "resources: [../../base\n")
	write(t, filepath.Join(root, "other", "kustomization.yaml"), "resources:\n  - ../base/deployment.yaml\n")
	if err := os.Symlink(filepath.Join(root, "base"), filepath.Join(root, "baselink")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(root, "vialink", "kustomization.yaml"), "resources:\n  - ../baselink\n")

	store := document.NewStore()
	type hit struct{ file, value string }
	collect := func(target string) []hit {
		var out []hit
		for _, r := range References([]string{root}, target, store) {
			if got := string(r.Content[r.Ref.Start:r.Ref.End]); got != r.Ref.Value {
				t.Errorf("range %q does not match value %q", got, r.Ref.Value)
			}
			rel, _ := filepath.Rel(root, r.Kustomization)
			out = append(out, hit{filepath.ToSlash(rel), r.Ref.Value})
		}
		return out
	}

	got := collect(filepath.Join(root, "base", "kustomization.yaml"))
	want := []hit{
		{"overlays/dev/kustomization.yaml", "../../base"},
		{"overlays/prod/kustomization.yaml", "../../base/"},
		{"vialink/kustomization.yaml", "../baselink"}, // matched through the symlink
	}
	if !slices.Equal(got, want) {
		t.Errorf("base references:\n got %v\nwant %v", got, want)
	}

	got = collect(filepath.Join(root, "base", "deployment.yaml"))
	want = []hit{
		{"base/kustomization.yaml", "deployment.yaml"},
		{"other/kustomization.yaml", "../base/deployment.yaml"},
		{"overlays/dev/kustomization.yaml", "../../base/deployment.yaml"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("deployment references:\n got %v\nwant %v", got, want)
	}

	// Unsaved edits count: remove the prod reference in a buffer only.
	store.Open(filepath.Join(root, "overlays", "prod", "kustomization.yaml"), 1, []byte("resources: []\n"))
	got = collect(filepath.Join(root, "base", "kustomization.yaml"))
	if len(got) != 2 {
		t.Errorf("after unsaved edit: %v", got)
	}

	if got := collect(filepath.Join(root, "nothing.yaml")); len(got) != 0 {
		t.Errorf("unreferenced: %v", got)
	}
}

func TestReferencesCircular(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "a", "kustomization.yaml"), "resources: [../b]\n")
	write(t, filepath.Join(root, "b", "kustomization.yaml"), "resources: [../a]\n")
	refs := References([]string{root}, filepath.Join(root, "a", "kustomization.yaml"), document.NewStore())
	if len(refs) != 1 || filepath.Base(filepath.Dir(refs[0].Kustomization)) != "b" {
		t.Fatalf("got %+v", refs)
	}
}

func TestRoots(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	write(t, filepath.Join(repo, ".git", "HEAD"), "")
	file := filepath.Join(repo, "apps", "x", "kustomization.yaml")
	write(t, file, "")

	cases := []struct {
		name      string
		workspace []string
		want      []string
	}{
		{"workspace root contains file", []string{repo}, []string{repo}},
		{"nested roots keep outermost", []string{filepath.Join(repo, "apps"), repo}, []string{repo}},
		{"unrelated root falls back to git root", []string{filepath.Join(root, "elsewhere")}, []string{repo}},
		{"no roots: git root", nil, []string{repo}},
	}
	for _, c := range cases {
		if got := Roots(c.workspace, file); !slices.Equal(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}

	// Outside any repository: the file's directory.
	lone := filepath.Join(root, "lone", "kustomization.yaml")
	write(t, lone, "")
	if got := Roots(nil, lone); len(got) != 1 || got[0] != filepath.Dir(lone) {
		// A .git above the temp dir (unlikely) would also be acceptable.
		if _, err := os.Stat(filepath.Join(got[0], ".git")); err != nil {
			t.Errorf("lone: got %v", got)
		}
	}
}
