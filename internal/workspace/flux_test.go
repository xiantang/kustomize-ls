package workspace

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/xiantang/kustomize-ls/internal/kustomize"
	"github.com/xiantang/kustomize-ls/internal/resolve"
)

func writeFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for p, content := range files {
		p = filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
}

func generator(name, ns string, copies ...[2]string) string {
	s := "apiVersion: source.extensions.fluxcd.io/v1beta1\nkind: ArtifactGenerator\nmetadata:\n  name: g\n  namespace: " + ns +
		"\nspec:\n  sources:\n    - alias: repo\n      kind: GitRepository\n      name: flux-system\n  artifacts:\n    - name: " + name + "\n      copy:\n"
	for _, c := range copies {
		s += "        - from: \"@repo/" + c[0] + "\"\n          to: \"@artifact/" + c[1] + "\"\n"
	}
	return s
}

func TestFluxArtifactMapping(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		".git": "gitdir: elsewhere",
		"clusters/a/gen.yaml": generator("apps", "flux-system",
			[2]string{"apps/base/**", "base/"}, [2]string{"apps/a/**", "env/"}, [2]string{"apps/a-override/**", "env/override/"}),
		"clusters/b/gen.yaml": generator("apps", "flux-system", [2]string{"apps/b/**", "env/"}),
		"clusters/other.yaml": generator("apps", "elsewhere", [2]string{"nope/**", ""}),
	})
	src := kustomize.SourceRef{Kind: "ExternalArtifact", Name: "apps", Namespace: "flux-system"}
	for _, tc := range []struct{ file, rel, want string }{
		{"clusters/a/ks.yaml", "env", "apps/a"},
		{"clusters/a/ks.yaml", "env/x/y", "apps/a/x/y"},
		{"clusters/a/ks.yaml", "env/override/z", "apps/a-override/z"}, // longest destination wins
		{"clusters/a/ks.yaml", "base", "apps/base"},
		{"clusters/b/ks.yaml", "env", "apps/b"}, // nearest generator wins
		{"clusters/b/sub/ks.yaml", "env", "apps/b"},
	} {
		got, err := fluxLocal(root, filepath.Join(root, tc.file), src, tc.rel)
		if err != nil || got != filepath.Join(root, tc.want) {
			t.Errorf("%s %q -> %q, %v; want %s", tc.file, tc.rel, got, err, tc.want)
		}
		back, ok := fluxArtifact(root, filepath.Join(root, tc.file), src, filepath.Join(root, tc.want))
		if !ok || back != tc.rel {
			t.Errorf("%s inverse of %s = %q, %v; want %q", tc.file, tc.want, back, ok, tc.rel)
		}
	}
	file := filepath.Join(root, "clusters/a/ks.yaml")
	if _, err := fluxLocal(root, file, src, "unmapped"); !errors.Is(err, resolve.ErrExternalSource) {
		t.Errorf("unmapped path: %v", err)
	}
	if _, err := fluxLocal(root, file, kustomize.SourceRef{Kind: "ExternalArtifact", Name: "missing"}, "env"); !errors.Is(err, resolve.ErrExternalSource) {
		t.Errorf("unknown artifact: %v", err)
	}
	if _, ok := fluxArtifact(root, file, src, filepath.Join(root, "apps/elsewhere")); ok {
		t.Error("a path outside every copy rule has no artifact path")
	}
	// apps/a/override is shadowed by the more specific env/override rule.
	if _, ok := fluxArtifact(root, file, src, filepath.Join(root, "apps/a/override")); ok {
		t.Error("a shadowed path has no artifact path")
	}
}

func TestFluxValueStyle(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{".git": "gitdir: elsewhere"})
	file := filepath.Join(root, "clusters/ks.yaml")
	for _, tc := range []struct {
		field     kustomize.Field
		old, base string
		target    string
		want      string
	}{
		{kustomize.FieldFluxPath, "./apps/prod", "", "apps/live", "./apps/live"},
		{kustomize.FieldFluxPath, "apps/prod/", "", "apps/live", "apps/live/"},
		{kustomize.FieldFluxPath, "/apps/prod", "", "apps/live", "/apps/live"},
		{kustomize.FieldFluxPath, "apps", "", "", "./"},
		{kustomize.FieldFluxComponents, "../c", "apps/prod", "apps/c2", "../c2"},
		{kustomize.FieldFluxComponents, "./c", "apps/prod", "apps/prod/c2", "./c2"},
	} {
		r := kustomize.Ref{Field: tc.field, Value: tc.old}
		got, ok := FluxValue(file, r, filepath.Join(root, tc.target), filepath.Join(root, tc.base))
		if !ok || got != tc.want {
			t.Errorf("%s %q -> %s = %q, %v; want %q", tc.field, tc.old, tc.target, got, ok, tc.want)
		}
	}
}
