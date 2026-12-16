package render

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xiantang/kustomize-ls/internal/document"
	"github.com/xiantang/kustomize-ls/internal/resolve"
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

func fixture(t *testing.T, rel string) string {
	t.Helper()
	p, err := filepath.Abs(filepath.Join("..", "..", "testdata", "fixtures", rel))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestBuildOverlay(t *testing.T) {
	out, err := Build(t.Context(), fixture(t, "basic/overlays/dev"), document.NewStore())
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	for _, want := range []string{"name: dev-app", "kind: Deployment", "kind: Service", "name: dev-dev-config"} {
		if !strings.Contains(s, want) {
			t.Errorf("output lacks %q:\n%s", want, s)
		}
	}
}

func TestBuildAcceptsKustomizationFilePath(t *testing.T) {
	if _, err := Build(t.Context(), fixture(t, "basic/overlays/prod/kustomization.yaml"), document.NewStore()); err != nil {
		t.Fatal(err)
	}
}

func TestBuildUsesUnsavedBuffers(t *testing.T) {
	store := document.NewStore()
	k := fixture(t, "basic/overlays/prod/kustomization.yaml")
	store.Open(k, 1, []byte("resources: [../../base]\nnamePrefix: unsaved-\n"))
	out, err := Build(t.Context(), filepath.Dir(k), store)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "name: unsaved-app") {
		t.Errorf("unsaved buffer ignored:\n%s", out)
	}
}

func TestBuildRefusals(t *testing.T) {
	root := t.TempDir()
	cases := map[string]struct {
		files map[string]string
		want  string
		is    error
	}{
		"remote resource": {
			files: map[string]string{"kustomization.yaml": "resources:\n  - https://github.com/org/repo//base?ref=v1\n"},
			is:    ErrNotOffline,
		},
		"remote in included base": {
			files: map[string]string{
				"kustomization.yaml":      "resources: [base]\n",
				"base/kustomization.yaml": "resources:\n  - github.com/org/repo/x?ref=v1\n",
			},
			is: ErrNotOffline,
		},
		"missing resource (kustomize would try git)": {
			files: map[string]string{"kustomization.yaml": "resources: [org/repo/x]\n"},
			is:    resolve.ErrNotFound,
		},
		"no kustomization": {
			files: map[string]string{"x.yaml": ""},
			is:    resolve.ErrNoKustomization,
		},
		"malformed": {
			files: map[string]string{"kustomization.yaml": "resources: [\n"},
			want:  "invalid yaml",
		},
		"helm is disabled": {
			files: map[string]string{"kustomization.yaml": "helmCharts:\n  - name: c\n    repo: https://example.com\n    version: 1.0.0\n"},
			want:  "helm",
		},
		"exec plugins are disabled": {
			files: map[string]string{
				"kustomization.yaml": "generators: [gen.yaml]\n",
				"gen.yaml": "apiVersion: example.com/v1\nkind: Gen\nmetadata:\n  name: g\n" +
					"  annotations:\n    config.kubernetes.io/function: |\n      exec:\n        path: /bin/sh\n",
			},
			want: "external plugins disabled",
		},
		"files outside the root are restricted": {
			files: map[string]string{
				"app/kustomization.yaml": "resources: [d.yaml]\npatches:\n  - path: ../outside.yaml\n",
				"app/d.yaml":             "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: d\n",
				"outside.yaml":           "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: d\n",
			},
			want: "security",
		},
	}
	i := 0
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			i++
			dir := filepath.Join(root, string(rune('a'+i)))
			for p, content := range c.files {
				write(t, filepath.Join(dir, p), content)
			}
			target := dir
			if _, ok := c.files["app/kustomization.yaml"]; ok {
				target = filepath.Join(dir, "app")
			}
			out, err := Build(t.Context(), target, document.NewStore())
			if err == nil {
				t.Fatalf("expected an error, got output:\n%s", out)
			}
			if c.is != nil && !errors.Is(err, c.is) {
				t.Errorf("err = %v, want %v", err, c.is)
			}
			if c.want != "" && !strings.Contains(strings.ToLower(err.Error()), c.want) {
				t.Errorf("err = %v, want it to mention %q", err, c.want)
			}
		})
	}
}

// Cancel at a predictable file boundary without relying on goroutine timing.
type cancelOnRead struct {
	*document.Store
	cancel    context.CancelFunc
	at, reads int
}

func (s *cancelOnRead) ReadFile(path string) ([]byte, error) {
	s.reads++
	if s.reads == s.at {
		s.cancel()
	}
	return s.Store.ReadFile(path)
}

func TestBuildCancellation(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "kustomization.yaml"), "resources: [one.yaml, two.yaml]\n")
	for _, name := range []string{"one", "two"} {
		write(t, filepath.Join(root, name+".yaml"), "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: "+name+"\n")
	}
	for _, tc := range []struct {
		name string
		at   int
	}{
		{"before build", 0},
		{"preflight", 1},
		{"krusty resource load", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			fs := &cancelOnRead{Store: document.NewStore(), cancel: cancel, at: tc.at}
			if tc.at == 0 {
				cancel()
			}
			out, err := Build(ctx, root, fs)
			if !errors.Is(err, context.Canceled) || out != nil || fs.reads != tc.at {
				t.Fatalf("got output %q, err %v, reads %d; want cancellation after %d reads", out, err, fs.reads, tc.at)
			}
		})
	}
}
