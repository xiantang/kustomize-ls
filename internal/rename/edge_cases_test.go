package rename

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xiantang/kustomize-ls/internal/document"
	"github.com/xiantang/kustomize-ls/internal/kustomize"
	"github.com/xiantang/kustomize-ls/internal/resolve"
	"github.com/xiantang/kustomize-ls/internal/uri"
	"github.com/xiantang/kustomize-ls/internal/workspace"
)

func TestRenameOutsideScanPreservesPathStyles(t *testing.T) {
	root := workspace.Canonical(tree(t, map[string]string{"old/kustomization.yaml": "resources: []"}))
	k := filepath.Join(root, "kustomization.yaml")
	content := func(name string) string {
		p := filepath.Join(root, name)
		return "resources:\n- ./" + name + "/\n- " + p + "\n- " + uri.FromPath(p) + "\n- https://example.invalid/repo\n"
	}
	store := document.NewStore()
	if err := os.WriteFile(k, []byte(content("old")), 0600); err != nil {
		t.Fatal(err)
	}
	p, err := New(t.Context(), k, refNamed(t, k, "./old/"), "new dir", nil, store, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := apply(t, root, p)["kustomization.yaml"]; got != content("new dir") {
		t.Errorf("rewritten paths:\n%s", got)
	}
	if got := rewrite("old", "relative", p.To); got != p.To {
		t.Errorf("incompatible path roots: %q", got)
	}
}

func TestRenameFluxSourceErrors(t *testing.T) {
	root := tree(t, map[string]string{".git": "", "plain.yaml": ""})
	k := filepath.Join(root, "flux.yaml")
	for value, want := range map[string]error{"plain.yaml": resolve.ErrNotADir, "../escape": resolve.ErrInvalid} {
		ref := kustomize.Ref{Field: kustomize.FieldFluxComponents, Value: value}
		if _, _, err := Placeholder(k, nil, ref); !errors.Is(err, want) {
			t.Errorf("placeholder %q: %v, want %v", value, err, want)
		}
	}
}

func TestRenameComponentWithUnmappedArtifactBase(t *testing.T) {
	root := tree(t, map[string]string{
		"apps/old/kustomization.yaml": "resources: []",
		"broken/kustomization.yaml":   "resources: [",
		".git":                        "",
		"generator.yaml": `apiVersion: source.extensions.fluxcd.io/v1beta1
kind: ArtifactGenerator
metadata: {name: gen, namespace: ns}
spec:
  sources: [{alias: repo, kind: GitRepository, name: repo}]
  artifacts:
    - name: apps
      copy: [{from: "@repo/apps/**", to: "@artifact/env/"}]
`,
		"flux.yaml": `apiVersion: kustomize.toolkit.fluxcd.io/v1
kind: Kustomization
metadata: {name: app, namespace: ns}
spec:
  sourceRef: {kind: ExternalArtifact, name: apps}
  path: missing
  components: [../env/old]
`,
	})
	k := filepath.Join(root, "flux.yaml")
	store := document.NewStore()
	ix := workspace.NewIndex(true)
	_, f, err := ix.Load(k, store)
	if err != nil || f == nil || len(f.Refs) != 2 {
		t.Fatalf("Flux references: %+v, %v", f, err)
	}
	ref := f.Refs[1]
	p, err := New(t.Context(), k, ref, "../env/new", []string{root}, store, ix)
	if err == nil || !strings.Contains(err.Error(), "can't be expressed") || len(p.Files) != 0 {
		t.Fatalf("rename through unmapped base: %+v, %v", p, err)
	}
}

type cancelOnRead struct {
	*document.Store
	cancel context.CancelFunc
}

func (s cancelOnRead) ReadFile(path string) ([]byte, error) {
	s.cancel()
	return s.Store.ReadFile(path)
}

func TestRenameCancellationDiscardsEdits(t *testing.T) {
	root := tree(t, map[string]string{"kustomization.yaml": "resources: [old]", "old": ""})
	k := filepath.Join(root, "kustomization.yaml")
	ref := refNamed(t, k, "old")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	store := cancelOnRead{document.NewStore(), cancel}
	// First cancel while loading the initiating file; then retry already canceled.
	for range 2 {
		p, err := New(ctx, k, ref, "new", nil, store, nil)
		if !errors.Is(err, context.Canceled) || len(p.Files) != 0 {
			t.Fatalf("canceled rename: %+v, %v", p, err)
		}
	}
}
