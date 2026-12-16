package rename

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/xiantang/kustomize-ls/internal/document"
	"github.com/xiantang/kustomize-ls/internal/kustomize"
	"github.com/xiantang/kustomize-ls/internal/workspace"
)

func tree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for p, c := range files {
		full := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func refNamed(t *testing.T, k, value string) kustomize.Ref {
	t.Helper()
	content, err := os.ReadFile(k)
	if err != nil {
		t.Fatal(err)
	}
	f, err := kustomize.Parse(content)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range f.Refs {
		if r.Value == value {
			return r
		}
	}
	t.Fatalf("no ref %q in %s", value, k)
	return kustomize.Ref{}
}

// apply returns each edited file's new content, relative to root.
func apply(t *testing.T, root string, p Plan) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, f := range p.Files {
		c := string(f.Content)
		edits := append([]Edit(nil), f.Edits...)
		sort.Slice(edits, func(i, j int) bool { return edits[i].Start > edits[j].Start })
		for _, e := range edits {
			c = c[:e.Start] + e.NewText + c[e.End:]
		}
		rel, _ := filepath.Rel(root, f.Path)
		out[filepath.ToSlash(rel)] = c
	}
	return out
}

func plan(t *testing.T, root, k, value, newValue string) (Plan, error) {
	t.Helper()
	kp := filepath.Join(root, k)
	return New(t.Context(), kp, refNamed(t, kp, value), newValue, []string{root}, document.NewStore(), workspace.NewIndex(false))
}

func TestRenameFile(t *testing.T) {
	root := tree(t, map[string]string{
		"app/kustomization.yaml":   "resources:\n  - service.yaml\n  - './deployment.yaml'\npatches:\n  - path: service.yaml\n",
		"app/service.yaml":         "kind: Service\n",
		"app/deployment.yaml":      "kind: Deployment\n",
		"other/kustomization.yaml": "resources:\n  - ../app/service.yaml\n  - \"../app/deployment.yaml\"\n",
	})
	p, err := plan(t, root, "app/kustomization.yaml", "service.yaml", "svc.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if p.From != filepath.Join(root, "app/service.yaml") || p.To != filepath.Join(root, "app/svc.yaml") {
		t.Errorf("move %s -> %s", p.From, p.To)
	}
	got := apply(t, root, p)
	want := map[string]string{
		"app/kustomization.yaml":   "resources:\n  - svc.yaml\n  - './deployment.yaml'\npatches:\n  - path: svc.yaml\n",
		"other/kustomization.yaml": "resources:\n  - ../app/svc.yaml\n  - \"../app/deployment.yaml\"\n",
	}
	if len(got) != len(want) {
		t.Errorf("edited %v", got)
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("%s:\n%s\nwant:\n%s", k, got[k], w)
		}
	}

	// Quoted, ./-prefixed entries keep their style; moving to a subdirectory.
	p, err = plan(t, root, "app/kustomization.yaml", "./deployment.yaml", "./workloads/deploy.yaml")
	if err != nil {
		t.Fatal(err)
	}
	got = apply(t, root, p)
	if !strings.Contains(got["app/kustomization.yaml"], "- './workloads/deploy.yaml'") || !strings.Contains(got["other/kustomization.yaml"], `- "../app/workloads/deploy.yaml"`) {
		t.Errorf("got %v", got)
	}
}

func TestRenameDirectory(t *testing.T) {
	root := tree(t, map[string]string{
		"base/kustomization.yaml":         "resources:\n  - deployment.yaml\n  - ../shared/cm.yaml\n",
		"base/deployment.yaml":            "kind: Deployment\n",
		"shared/cm.yaml":                  "kind: ConfigMap\n",
		"overlays/dev/kustomization.yaml": "resources:\n  - ../../base\n  - ../../base/deployment.yaml\n",
	})
	// Same depth: only references from outside change.
	p, err := plan(t, root, "overlays/dev/kustomization.yaml", "../../base", "../../core")
	if err != nil {
		t.Fatal(err)
	}
	got := apply(t, root, p)
	if len(got) != 1 || got["overlays/dev/kustomization.yaml"] != "resources:\n  - ../../core\n  - ../../core/deployment.yaml\n" {
		t.Errorf("same depth: %v", got)
	}
	// Deeper: the moved kustomization's outward entry changes too, its
	// inward entry does not.
	p, err = plan(t, root, "overlays/dev/kustomization.yaml", "../../base", "../../lib/base")
	if err != nil {
		t.Fatal(err)
	}
	got = apply(t, root, p)
	if got["base/kustomization.yaml"] != "resources:\n  - deployment.yaml\n  - ../../shared/cm.yaml\n" {
		t.Errorf("moved kustomization: %q", got["base/kustomization.yaml"])
	}
	if got["overlays/dev/kustomization.yaml"] != "resources:\n  - ../../lib/base\n  - ../../lib/base/deployment.yaml\n" {
		t.Errorf("overlay: %q", got["overlays/dev/kustomization.yaml"])
	}
}

func TestRenameErrors(t *testing.T) {
	root := tree(t, map[string]string{
		"app/kustomization.yaml":     "resources:\n  - a.yaml\n  - b.yaml\n  - missing.yaml\n  - https://example.com/x.yaml\n  - sub\n",
		"app/a.yaml":                 "",
		"app/b.yaml":                 "",
		"app/sub/kustomization.yaml": "",
	})
	for _, c := range []struct{ value, newValue, want string }{
		{"a.yaml", "b.yaml", "already exists"},
		{"a.yaml", "a.yaml", "same"},
		{"a.yaml", "https://example.com/y.yaml", "remote"},
		{"a.yaml", "  ", "invalid"},
		{"missing.yaml", "m.yaml", "does not exist"},
		{"https://example.com/x.yaml", "y.yaml", "remote"},
		{"sub", "sub/inner", "into itself"},
	} {
		_, err := plan(t, root, "app/kustomization.yaml", c.value, c.newValue)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s -> %s: err = %v, want %q", c.value, c.newValue, err, c.want)
		}
	}
}

func TestPlaceholder(t *testing.T) {
	root := tree(t, map[string]string{"k/kustomization.yaml": "resources:\n  - \"a.yaml\"\n  - https://x.io/y\n", "k/a.yaml": ""})
	k := filepath.Join(root, "k/kustomization.yaml")
	content, _ := os.ReadFile(k)
	s, e, err := Placeholder(k, content, refNamed(t, k, "a.yaml"))
	if err != nil || string(content[s:e]) != "a.yaml" {
		t.Errorf("got %q, %v", content[s:e], err)
	}
	if _, _, err := Placeholder(k, content, refNamed(t, k, "https://x.io/y")); err == nil {
		t.Error("remote placeholder")
	}
}

func TestQuote(t *testing.T) {
	for orig, want := range map[string]string{"plain": "x y", "'q'": "'x y'", `"q"`: `"x y"`} {
		if got := quote([]byte(orig), "x y"); got != want {
			t.Errorf("quote(%s) = %s", orig, got)
		}
	}
	if got := quote([]byte("p"), "it's"); got != "it's" {
		t.Errorf("got %s", got)
	}
	if got := quote([]byte("'p'"), "it's"); got != "'it''s'" {
		t.Errorf("got %s", got)
	}
	if got := quote([]byte("p"), "#x"); got != `"#x"` {
		t.Errorf("got %s", got)
	}
}

func TestMove(t *testing.T) {
	root := tree(t, map[string]string{
		"base/kustomization.yaml": "resources:\n  - deployment.yaml\n",
		"base/deployment.yaml":    "kind: Deployment\n",
		"dev/kustomization.yaml":  "resources:\n  - ../base\n",
	})
	ix := workspace.NewIndex(false)
	p := Move(filepath.Join(root, "base/deployment.yaml"), filepath.Join(root, "base/deploy.yaml"), []string{root}, document.NewStore(), ix)
	if got := apply(t, root, p); len(got) != 1 || got["base/kustomization.yaml"] != "resources:\n  - deploy.yaml\n" {
		t.Errorf("file: %v", got)
	}
	p = Move(filepath.Join(root, "base"), filepath.Join(root, "core"), []string{root}, document.NewStore(), ix)
	if got := apply(t, root, p); len(got) != 1 || got["dev/kustomization.yaml"] != "resources:\n  - ../core\n" {
		t.Errorf("dir: %v", got)
	}
	// An unreferenced file and a move into itself produce nothing.
	if p := Move(filepath.Join(root, "dev/notes.txt"), filepath.Join(root, "dev/n.txt"), []string{root}, document.NewStore(), ix); len(p.Files) != 0 {
		t.Errorf("unreferenced: %v", p.Files)
	}
	if p := Move(filepath.Join(root, "base"), filepath.Join(root, "base/x"), []string{root}, document.NewStore(), ix); len(p.Files) != 0 {
		t.Errorf("into itself: %v", p.Files)
	}
}
