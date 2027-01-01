package complete

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xiantang/kustomize-ls/internal/kustomize"
)

// at runs At with the cursor at the "|" marker in src.
func at(t *testing.T, src string) (Context, bool, string) {
	t.Helper()
	i := strings.Index(src, "|")
	if i < 0 {
		t.Fatal("no cursor marker")
	}
	content := src[:i] + src[i+1:]
	return func() (Context, bool, string) { c, ok := At([]byte(content), i); return c, ok, content }()
}

func TestAt(t *testing.T) {
	cases := []struct {
		name, src string
		field     kustomize.Field
		prefix    string
		segment   string // text from Start to cursor
	}{
		{"empty resources item", "resources:\n  - |", kustomize.FieldResources, "", ""},
		{"UTF-8 BOM", "\ufeffresources:\n  - ../ba|", kustomize.FieldResources, "../ba", "ba"},
		{"partial resources item", "resources:\n  - ../ba|", kustomize.FieldResources, "../ba", "ba"},
		{"quoted", "resources:\n  - '../ba|", kustomize.FieldResources, "../ba", "ba"},
		{"after other items", "kind: Kustomization\nresources:\n  - a.yaml\n  # comment\n\n  - sub/|", kustomize.FieldResources, "sub/", ""},
		{"components", "components:\n- ../c|", kustomize.FieldComponents, "../c", "c"},
		{"patches path", "patches:\n  - path: pa|", kustomize.FieldPatches, "pa", "pa"},
		{"patches path after target", "patches:\n  - target:\n      kind: X\n    path: dir/p|", kustomize.FieldPatches, "dir/p", "p"},
		{"configMapGenerator files", "configMapGenerator:\n  - name: c\n    files:\n      - conf|", kustomize.FieldConfigMapGenerator, "conf", "conf"},
		{"files key=path", "configMapGenerator:\n  - name: c\n    files:\n      - k=dir/v|", kustomize.FieldConfigMapGenerator, "dir/v", "v"},
		{"secretGenerator env", "secretGenerator:\n  - name: s\n    env: .e|", kustomize.FieldSecretGenerator, ".e", ".e"},
		{"helm valuesFile", "helmCharts:\n  - name: c\n    valuesFile: va|", kustomize.FieldHelmCharts, "va", "va"},
		{"openapi path", "openapi:\n  path: sch|", kustomize.FieldOpenAPI, "sch", "sch"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ctx, ok, content := at(t, c.src)
			if !ok {
				t.Fatal("no completion context")
			}
			cursor := strings.Index(c.src, "|")
			if ctx.Field != c.field || ctx.Prefix != c.prefix || content[ctx.Start:cursor] != c.segment {
				t.Errorf("got %+v segment %q; want %s %q %q", ctx, content[ctx.Start:cursor], c.field, c.prefix, c.segment)
			}
		})
	}
}

func TestAtNoContext(t *testing.T) {
	for name, src := range map[string]string{
		"top-level key":          "resour|",
		"top-level value":        "namePrefix: de|",
		"literals are not paths": "configMapGenerator:\n  - name: c\n    literals:\n      - K=v|",
		"name key":               "configMapGenerator:\n  - name: c|",
		"patch target kind":      "patches:\n  - target:\n      kind: De|",
		"unknown list":           "images:\n  - na|",
		"inline patch body":      "patches:\n  - patch: |-\n      - op: replace\n        path: /spec|",
		"after a space":          "resources:\n  - a b|",
		"comment":                "resources:\n  - a # x|",
		"labels pairs":           "labels:\n  - pairs:\n      app: x|",
	} {
		t.Run(name, func(t *testing.T) {
			if ctx, ok, _ := at(t, src); ok {
				t.Errorf("unexpected context %+v", ctx)
			}
		})
	}
}

func TestInvalidCursorOffsets(t *testing.T) {
	src := []byte("patches:\n  - pa")
	for _, offset := range []int{-1, len(src) + 1} {
		if _, ok := At(src, offset); ok {
			t.Errorf("path context for invalid offset %d", offset)
		}
		if _, ok := KeyAt(src, offset); ok {
			t.Errorf("key context for invalid offset %d", offset)
		}
	}
}

func TestCandidates(t *testing.T) {
	root := t.TempDir()
	k := filepath.Join(root, "app", "kustomization.yaml")
	for _, p := range []string{"app/kustomization.yaml", "app/deploy.yaml", "app/data.json", "app/.hidden.env", "base/kustomization.yaml", "bar.txt"} {
		full := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(root, "app", "patches"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "base"), filepath.Join(root, "app", "linked")); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(k)

	names := func(cs []Candidate) string {
		var b []string
		for _, c := range cs {
			n := c.Name
			if c.IsDir {
				n += "/"
			}
			b = append(b, n)
		}
		return strings.Join(b, " ")
	}
	cases := map[string]string{
		"":         "linked/ patches/ data.json deploy.yaml", // dirs first; self and hidden excluded
		"d":        "data.json deploy.yaml",
		".":        ".hidden.env",
		"../":      "app/ base/ bar.txt",
		"../ba":    "base/ bar.txt",
		"../base/": "kustomization.yaml",
		"nope/":    "",
	}
	for prefix, want := range cases {
		if got := names(Candidates(dir, k, prefix)); got != want {
			t.Errorf("Candidates(%q) = %q, want %q", prefix, got, want)
		}
	}
}

func TestDirectlyUnderTopWithoutParent(t *testing.T) {
	// After deleting the parent line, a comment and sibling alone don't
	// establish the enclosing mapping.
	const fragment = "# Helm settings\r\n  chartHome: charts\r\n"
	if directlyUnderTop([]byte(fragment+"  conf"), len(fragment), 2) {
		t.Fatal("indented sibling treated as a top-level parent")
	}
}

func TestKeyAt(t *testing.T) {
	cases := []struct {
		name, src, prefix string
		keys              []string
	}{
		{"partial key in patches item", "patches:\n  - pa|", "pa", []string{"path"}},
		{"UTF-8 BOM", "\ufeffpatches:\n  - pa|", "pa", []string{"path"}},
		{"full word", "patches:\n  - path|", "path", []string{"path"}},
		{"empty item", "patches:\n- |", "", []string{"path"}},
		{"sibling of target", "patches:\n  - target:\n      kind: X\n    p|", "p", []string{"path"}},
		{"helm valuesFile", "helmCharts:\n  - name: c\n    val|", "val", []string{"valuesFile"}},
		{"helm item keys", "helmCharts:\n  - |", "", []string{"additionalValuesFiles", "valuesFile"}},
		{"generator list keys", "configMapGenerator:\n  - name: c\n    |", "", []string{"env", "envs", "files"}},
		{"generator files", "secretGenerator:\n  - name: s\n    fi|", "fi", []string{"files"}},
		{"openapi path", "openapi:\n  pa|", "pa", []string{"path"}},
		{"helmGlobals", "helmGlobals:\n  c|", "c", []string{"chartHome", "configHome"}},
		{"helmGlobals after a key", "helmGlobals:\n  chartHome: charts\n  conf|", "conf", []string{"configHome"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cursor := strings.Index(c.src, "|")
			content := c.src[:cursor] + c.src[cursor+1:]
			ctx, ok := KeyAt([]byte(content), cursor)
			if !ok {
				t.Fatal("no key context")
			}
			if ctx.Prefix != c.prefix || content[ctx.Start:cursor] != c.prefix || keyNames(ctx.Keys) != strings.Join(c.keys, ",") {
				t.Errorf("got %+v", ctx)
			}
		})
	}
	for name, src := range map[string]string{
		"top-level key":     "pa|",
		"resources item":    "resources:\n  - pa|",
		"orphan key":        "  pa|",
		"missing list item": "patches:\n  pa|",
		"list in map":       "openapi:\n  - pa|",
		"nested list item":  "patches:\n  - target:\n      - pa|",
		"no matching key":   "patches:\n  - tar|",
		"inside target":     "patches:\n  - target:\n      pa|",
		"inline patch body": "patches:\n  - patch: |-\n      pa|",
		"value after colon": "patches:\n  - path: pa|",
	} {
		t.Run("none/"+name, func(t *testing.T) {
			i := strings.Index(src, "|")
			if ctx, ok := KeyAt([]byte(src[:i]+src[i+1:]), i); ok {
				t.Errorf("unexpected context %+v", ctx)
			}
		})
	}
}

func keyNames(keys []Key) string {
	var names []string
	for _, k := range keys {
		names = append(names, k.Name)
	}
	return strings.Join(names, ",")
}
