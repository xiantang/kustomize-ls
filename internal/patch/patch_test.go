package patch

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	yaml "go.yaml.in/yaml/v3"

	"github.com/xiantang/kustomize-ls/internal/document"
	"github.com/xiantang/kustomize-ls/internal/kustomize"
)

func at(t *testing.T, src string) (Context, bool, string) {
	t.Helper()
	i := strings.Index(src, "|")
	content := src[:i] + src[i+1:]
	c, ok := At([]byte(content), i)
	return c, ok, content
}

func TestAt(t *testing.T) {
	cases := []struct {
		name, src string
		kind      Kind
		prefix    string
		parent    string
		rooted    bool
		present   []string
	}{
		{"key after op", "- op: replace\n  pa|", KindKey, "pa", "", false, []string{"op"}},
		{"key on dash line", "- op: add\n  path: /a\n- o|", KindKey, "o", "", false, nil},
		{"empty key", "- op: replace\n  path: /x\n  |", KindKey, "", "", false, []string{"op", "path"}},
		{"key between keys", "- op: replace\n  |\n  value: 3\n- op: remove\n  path: /y\n", KindKey, "", "", false, []string{"op", "value"}},
		{"op value", "- op: re|", KindOp, "re", "", false, nil},
		{"op value quoted", "- path: /a\n  op: 'a|", KindOp, "a", "", false, nil},
		{"pointer root, nothing typed", "- op: replace\n  path: |", KindPointer, "", "", false, nil},
		{"pointer first segment", "- op: replace\n  path: /sp|", KindPointer, "sp", "", true, nil},
		{"pointer nested", "- op: replace\n  path: /spec/template/spec/con|", KindPointer, "con", "/spec/template/spec", true, nil},
		{"pointer after slash", "- op: move\n  from: /spec/|", KindPointer, "", "/spec", true, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ctx, ok, content := at(t, c.src)
			if !ok {
				t.Fatal("no context")
			}
			cursor := strings.Index(c.src, "|")
			if ctx.Kind != c.kind || ctx.Prefix != c.prefix || ctx.Parent != c.parent || ctx.Rooted != c.rooted || content[ctx.Start:cursor] != c.prefix {
				t.Errorf("got %+v", ctx)
			}
			if c.kind == KindKey && !slices.Equal(ctx.Present, c.present) {
				t.Errorf("present = %v, want %v", ctx.Present, c.present)
			}
		})
	}
}

func TestAtNoContext(t *testing.T) {
	for _, offset := range []int{-1, 1} {
		if _, ok := At(nil, offset); ok {
			t.Errorf("unexpected context for empty patch at %d", offset)
		}
	}
	for name, src := range map[string]string{
		"inside value mapping": "- op: add\n  path: /metadata/labels\n  value:\n    ap|",
		"value scalar":         "- op: add\n  value: fo|",
		"no list":              "kind: Deployment\nmet|",
	} {
		t.Run(name, func(t *testing.T) {
			if ctx, ok, _ := at(t, src); ok {
				t.Errorf("unexpected %+v", ctx)
			}
		})
	}
}

type interruptedStore struct {
	*document.Store
	path   string
	cancel context.CancelFunc
}

func (s interruptedStore) ReadFile(path string) ([]byte, error) {
	if path == s.path {
		if s.cancel == nil {
			return nil, os.ErrNotExist
		}
		s.cancel()
	}
	return s.Store.ReadFile(path)
}

func TestTargetDocumentsInterruptedRead(t *testing.T) {
	root := t.TempDir()
	k := filepath.Join(root, "kustomization.yaml")
	write(t, k, "resources: [first.yaml, second.yaml]\n")
	first := filepath.Join(root, "first.yaml")
	write(t, first, "kind: Service\n")
	write(t, filepath.Join(root, "second.yaml"), deployment)
	fs := interruptedStore{Store: document.NewStore(), path: first}
	sel := &kustomize.Selector{}
	// A file disappearing between resolution and read should not hide its siblings.
	got := TargetDocuments(t.Context(), k, sel, fs)
	if len(got) != 1 || !Matches(got[0], &kustomize.Selector{Kind: "Deployment"}) {
		t.Fatalf("expected the remaining deployment, got %v", got)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	fs.cancel = cancel
	if got := TargetDocuments(ctx, k, sel, fs); got != nil || ctx.Err() == nil {
		t.Fatalf("canceled read should discard partial results, got %v", got)
	}
}

const deployment = `apiVersion: apps/v1
kind: Deployment
metadata:
  name: web
  namespace: prod
spec:
  replicas: 2
  template:
    spec:
      containers:
        - name: app
          image: nginx:1.27
        - name: sidecar
          image: envoy
  a/b~c: odd
`

func parse(t *testing.T, s string) *yaml.Node {
	t.Helper()
	var n yaml.Node
	if err := yaml.Unmarshal([]byte(s), &n); err != nil {
		t.Fatal(err)
	}
	return &n
}

func segs(cs []Child) []string {
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = c.Segment + "=" + c.Detail
	}
	return out
}

func TestPreviewDocumentAndRoot(t *testing.T) {
	doc := parse(t, deployment)
	if got := preview(doc); got != "" {
		t.Errorf("document wrapper preview = %q, want empty", got)
	}
	if got := preview(doc.Content[0]); got != "{…}" {
		t.Errorf("mapping root preview = %q, want {…}", got)
	}
}

func TestChildren(t *testing.T) {
	doc := parse(t, deployment)
	cases := map[string][]string{
		"":                                 {"apiVersion=apps/v1", "kind=Deployment", "metadata={…}", "spec={…}"},
		"/spec":                            {"replicas=2", "template={…}", "a~1b~0c=odd"},
		"/spec/template/spec/containers":   {"0={…}", "1={…}", "-=end of list (add)"},
		"/spec/template/spec/containers/1": {"name=sidecar", "image=envoy"},
		"/spec/a~1b~0c":                    {},
	}
	for parent, want := range cases {
		got, ok := Children(doc, parent)
		if !ok || !slices.Equal(segs(got), want) {
			t.Errorf("Children(%q) = %v, %v; want %v", parent, segs(got), ok, want)
		}
	}
	if _, ok := Children(doc, "/spec/nope"); ok {
		t.Error("missing parent reported ok")
	}
	if _, ok := Children(doc, "/spec/template/spec/containers/9"); ok {
		t.Error("out-of-range index reported ok")
	}
}

func TestAliasPreviews(t *testing.T) {
	doc := parse(t, "defaults: &defaults\n  ports: [80, 443]\n  description: "+strings.Repeat("x", 50)+"\nitem: *defaults\n")
	got, ok := Children(doc, "/item")
	want := []string{"ports=[2 items]", "description=" + strings.Repeat("x", 37) + "…"}
	if !ok || !slices.Equal(segs(got), want) {
		t.Fatalf("alias preview = %v, ok=%v", segs(got), ok)
	}
}

func TestTargetDocumentsPartialGraph(t *testing.T) {
	root := t.TempDir()
	k := filepath.Join(root, "kustomization.yaml")
	write(t, k, "resources: [missing.yaml, broken, app.yaml, ./app.yaml]\n")
	write(t, filepath.Join(root, "broken", "kustomization.yaml"), "resources: [")
	write(t, filepath.Join(root, "app.yaml"), "not a resource\n---\n"+deployment)
	store := document.NewStore()
	sel := &kustomize.Selector{}
	got := TargetDocuments(t.Context(), k, sel, store)
	if len(got) != 1 || !Matches(got[0], &kustomize.Selector{Kind: "Deployment", Name: "web"}) {
		t.Fatalf("want just one copy of web, got %v", got)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if docs := TargetDocuments(ctx, k, sel, store); docs != nil {
		t.Errorf("canceled traversal returned %v", docs)
	}
	if docs := TargetDocuments(t.Context(), filepath.Join(root, "missing.yaml"), sel, store); len(docs) != 0 {
		t.Errorf("missing root yielded %v", docs)
	}
}

func TestMatches(t *testing.T) {
	doc := parse(t, deployment)
	for sel, want := range map[kustomize.Selector]bool{
		{}:                                      true,
		{Kind: "Deployment"}:                    true,
		{Kind: "Service"}:                       false,
		{Group: "apps", Version: "v1"}:          true,
		{Group: "", Version: "v1"}:              true, // empty group matches any
		{Group: "batch"}:                        false,
		{Name: "web"}:                           true,
		{Name: "we"}:                            false, // anchored
		{Name: "w.*"}:                           true,
		{Namespace: "prod", Kind: "Deployment"}: true,
		{Namespace: "dev"}:                      false,
		{Name: "["}:                             false, // invalid regex: exact match
	} {
		if got := Matches(doc, &sel); got != want {
			t.Errorf("Matches(%+v) = %v", sel, got)
		}
	}
	core := parse(t, "apiVersion: v1\nkind: Service\nmetadata: {name: s}\n")
	if !Matches(core, &kustomize.Selector{Version: "v1", Kind: "Service"}) || Matches(core, &kustomize.Selector{Group: "apps"}) {
		t.Error("core group handling")
	}
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestTargetDocuments(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "base", "kustomization.yaml"), "resources: [all.yaml]\n")
	write(t, filepath.Join(root, "base", "all.yaml"), deployment+"---\napiVersion: v1\nkind: Service\nmetadata:\n  name: web\n")
	write(t, filepath.Join(root, "overlay", "kustomization.yaml"), "resources: [../base, extra.yaml, ../overlay]\n") // self-loop is harmless
	write(t, filepath.Join(root, "overlay", "extra.yaml"), "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: other\n")
	k := filepath.Join(root, "overlay", "kustomization.yaml")
	store := document.NewStore()

	names := func(docs []*yaml.Node) []string {
		var out []string
		for _, d := range docs {
			c, _ := Children(d, "/metadata")
			for _, x := range c {
				if x.Segment == "name" {
					out = append(out, x.Detail)
				}
			}
		}
		return out
	}
	if got := names(TargetDocuments(t.Context(), k, &kustomize.Selector{Kind: "Deployment"}, store)); !slices.Equal(sorted(got), []string{"other", "web"}) {
		t.Errorf("deployments = %v", got)
	}
	if got := names(TargetDocuments(t.Context(), k, &kustomize.Selector{Kind: "Service", Name: "web"}, store)); !slices.Equal(got, []string{"web"}) {
		t.Errorf("service = %v", got)
	}
	if got := TargetDocuments(t.Context(), k, nil, store); got != nil {
		t.Errorf("nil selector = %v", got)
	}
}

func TestLooksLikeJSONPatch(t *testing.T) {
	if !LooksLikeJSONPatch([]byte("- op: replace\n  path: /a\n")) || LooksLikeJSONPatch([]byte("apiVersion: v1\nkind: X\n")) {
		t.Error("detection")
	}
}

func sorted(s []string) []string { s = slices.Clone(s); slices.Sort(s); return s }
