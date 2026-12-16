package crd

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func fixtureRegistry(t *testing.T) *Registry {
	t.Helper()
	path := filepath.Join("..", "..", "testdata", "fixtures", "crd", "crds", "widget.yaml")
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	reg := NewRegistry(Parse(path, content))
	if reg.Len() != 2 {
		t.Fatalf("definitions = %d, want 2 (v1, v1alpha1)", reg.Len())
	}
	return reg
}

func TestParseAndLookup(t *testing.T) {
	reg := fixtureRegistry(t)
	d := reg.Lookup("example.com/v1", "Widget")
	if d == nil || !d.Storage {
		t.Fatalf("Lookup v1 = %+v", d)
	}
	if reg.Lookup("example.com/v2", "Widget") != nil || reg.Lookup("v1", "Widget") != nil {
		t.Fatal("unexpected match")
	}
	spec, ok := d.Schema.AtPath([]string{"spec", "ports", "[]", "port"})
	if !ok || spec == nil || !spec.IntOrString {
		t.Fatalf("ports[].port = %+v, %v", spec, ok)
	}
	if _, ok := d.Schema.AtPath([]string{"spec", "nope"}); ok {
		t.Fatal("unknown key accepted")
	}
	// metadata is implied.
	if m, ok := d.Schema.AtPath([]string{"metadata", "labels"}); !ok || m.TypeName() != "map[string]string" {
		t.Fatalf("metadata.labels = %+v", m)
	}
	if got := reg.Match("", "", "Widget"); len(got) != 2 || got[0].Version != "v1" {
		t.Fatalf("Match storage first: %v", got)
	}
}

func TestParseV1beta1(t *testing.T) {
	content := []byte(`apiVersion: apiextensions.k8s.io/v1beta1
kind: CustomResourceDefinition
spec:
  group: old.example.com
  version: v1
  names: {kind: Gadget}
  validation:
    openAPIV3Schema:
      properties:
        spec:
          properties:
            mode: {type: string}
`)
	reg := NewRegistry(Parse("x.yaml", content))
	d := reg.Lookup("old.example.com/v1", "Gadget")
	if d == nil {
		t.Fatal("no definition")
	}
	if s, ok := d.Schema.AtPath([]string{"spec", "mode"}); !ok || s.Type != "string" {
		t.Fatalf("spec.mode = %+v", s)
	}
}

func TestParseIgnoresGarbage(t *testing.T) {
	for _, in := range []string{"", "CustomResourceDefinition: [", "kind: CustomResourceDefinition\n", "- a\n"} {
		if got := Parse("x", []byte(in)); len(got) != 0 {
			t.Errorf("%q: %v", in, got)
		}
	}
}

// at splits text at "|" and returns the content and cursor offset.
func at(text string) ([]byte, int) {
	i := strings.Index(text, "|")
	return []byte(text[:i] + text[i+1:]), i
}

func TestAt(t *testing.T) {
	tests := []struct {
		name    string
		text    string
		kind    CtxKind
		path    []string
		key     string
		prefix  string
		present []string
	}{
		{"root key", "apiVersion: example.com/v1\nkind: Widget\nsp|", CtxKey, nil, "", "sp", []string{"apiVersion", "kind"}},
		{"nested key", "kind: Widget\nspec:\n  size: 1\n  co|\n  enabled: true\n", CtxKey, []string{"spec"}, "", "co", []string{"size", "enabled"}},
		{"empty line", "spec:\n  size: 1\n  |\n", CtxKey, []string{"spec"}, "", "", []string{"size"}},
		{"list item first key", "spec:\n  ports:\n    - na|\n", CtxKey, []string{"spec", "ports", "[]"}, "", "na", nil},
		{"list item next key", "spec:\n  ports:\n    - name: a\n      po|\n", CtxKey, []string{"spec", "ports", "[]"}, "", "po", []string{"name"}},
		{"compact list", "spec:\n  ports:\n  - name: a\n    po|\n", CtxKey, []string{"spec", "ports", "[]"}, "", "po", []string{"name"}},
		{"second item", "spec:\n  ports:\n    - name: a\n      port: 1\n    - name: b\n      p|\n", CtxKey, []string{"spec", "ports", "[]"}, "", "p", []string{"name"}},
		{"value", "spec:\n  color: r|\n", CtxValue, []string{"spec"}, "color", "r", nil},
		{"quoted value", "spec:\n  color: \"b|\n", CtxValue, []string{"spec"}, "color", "b", nil},
		{"second document", "kind: A\n---\nkind: Widget\nspec:\n  s|\n", CtxKey, []string{"spec"}, "", "s", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			content, off := at(tt.text)
			ctx, ok := At(content, off)
			if !ok {
				t.Fatal("no context")
			}
			if ctx.Kind != tt.kind || !reflect.DeepEqual(ctx.Path, tt.path) || ctx.Key != tt.key || ctx.Prefix != tt.prefix {
				t.Fatalf("got kind=%d path=%q key=%q prefix=%q", ctx.Kind, ctx.Path, ctx.Key, ctx.Prefix)
			}
			if strings.TrimPrefix(string(content[ctx.Start:off]), `"`) != tt.prefix {
				t.Fatalf("Start..cursor = %q", content[ctx.Start:off])
			}
			if tt.present != nil && !reflect.DeepEqual(ctx.Present, tt.present) {
				t.Fatalf("present = %q, want %q", ctx.Present, tt.present)
			}
		})
	}
}

func TestAtHeaderAndNoContext(t *testing.T) {
	content, off := at("apiVersion: \"example.com/v1\" # c\nkind: Widget\nspec:\n  |")
	ctx, ok := At(content, off)
	if !ok || ctx.APIVersion != "example.com/v1" || ctx.ResourceKind != "Widget" {
		t.Fatalf("header = %+v", ctx)
	}
	for _, text := range []string{"spec:\n  size:|", "spec: [a, |]", "spec:\n  size: 1 # c|"} {
		content, off := at(text)
		if ctx, ok := At(content, off); ok {
			t.Errorf("%q: unexpected context %+v", text, ctx)
		}
	}
}

func TestKeyAt(t *testing.T) {
	content, off := at("kind: Widget\nspec:\n  por|ts:\n    - name: a\n")
	ctx, ok := KeyAt(content, off)
	if !ok || ctx.Key != "ports" || !reflect.DeepEqual(ctx.Path, []string{"spec"}) || string(content[ctx.Start:ctx.End]) != "ports" {
		t.Fatalf("KeyAt = %+v", ctx)
	}
	if _, ok := KeyAt(content, len("kind: Wid")); ok {
		t.Fatal("value matched as key")
	}
}

func TestValidate(t *testing.T) {
	reg := fixtureRegistry(t)
	content := []byte(`apiVersion: example.com/v1
kind: Widget
metadata:
  name: demo
  labels: {a: b}
  bogusMeta: 1
spec:
  size: "3"
  color: green
  enabled: true
  colour: red
  ports:
    - name: http
      port: 80
    - name: https
      port: https
      extra: 1
  selector:
    app: x
  extra:
    anything: [1, 2]
  $patch: replace
---
apiVersion: v1
kind: ConfigMap
data: {x: y}
`)
	issues, matched := Validate(content, reg)
	if !matched {
		t.Fatal("not matched")
	}
	var got []string
	for _, is := range issues {
		got = append(got, is.Code+" "+string(content[is.Start:is.End])+" "+is.Message)
	}
	want := []string{
		`crd-unknown-field bogusMeta unknown field "bogusMeta" in Widget metadata`,
		`crd-type "3" spec.size: expected integer, got string`,
		`crd-enum green spec.color: "green" is not one of red, blue`,
		`crd-unknown-field colour unknown field "colour" in Widget spec`,
		`crd-unknown-field extra unknown field "extra" in Widget spec.ports[1]`,
	}
	if !slices.Equal(got, want) {
		t.Fatalf("issues:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	if _, matched := Validate([]byte("apiVersion: v1\nkind: ConfigMap\n"), reg); matched {
		t.Fatal("ConfigMap matched")
	}
	if issues, _ := Validate([]byte("kind: [\n"), reg); len(issues) != 0 {
		t.Fatal("issues for malformed YAML")
	}
}

func TestExpand(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"a/one.yaml", "a/b/two.yml", "a/b/notes.txt", "a/.hidden/three.yaml", "c/four.json"} {
		p := filepath.Join(dir, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rel := func(paths []string) []string {
		var out []string
		for _, p := range paths {
			r, _ := filepath.Rel(dir, p)
			out = append(out, filepath.ToSlash(r))
		}
		return out
	}
	tests := []struct {
		patterns []string
		want     []string
	}{
		{[]string{"a"}, []string{"a/b/two.yml", "a/one.yaml"}},
		{[]string{"a/*.yaml"}, []string{"a/one.yaml"}},
		{[]string{"**/*.yml"}, []string{"a/b/two.yml"}},
		{[]string{"a/**"}, []string{"a/b/two.yml", "a/one.yaml"}},
		{[]string{"c/four.json", filepath.Join(dir, "a", "one.yaml"), "missing"}, []string{"c/four.json", "a/one.yaml"}},
	}
	for _, tt := range tests {
		if got := rel(Expand(t.Context(), dir, tt.patterns)); !slices.Equal(got, tt.want) {
			t.Errorf("%q: got %q, want %q", tt.patterns, got, tt.want)
		}
	}
}

func TestDocumentSeparator(t *testing.T) {
	for _, sep := range []string{"---", "--- # next", "..."} {
		doc := []byte("kind: Widget\n" + sep + "\nkind: Gadget\n")
		for _, query := range []func([]byte, int) (Context, bool){At, KeyAt} {
			if _, ok := query(doc, len("kind: Widget\n-")); ok {
				t.Errorf("unexpected context on %q", sep)
			}
		}
	}
}

func TestSchemalessCRD(t *testing.T) {
	for _, schema := range []string{"", "  validation: {openAPIV3Schema: {type: object}}\n"} {
		reg := NewRegistry(Parse("old.yaml", []byte(`apiVersion: apiextensions.k8s.io/v1beta1
kind: CustomResourceDefinition
spec:
  group: example.com
  version: v1
  names: {kind: Widget}
`+schema)))
		doc := []byte("apiVersion: example.com/v1\nkind: Widget\nspec: {size: 1}\nstatus: {}\n")
		if issues, matched := Validate(doc, reg); !matched || len(issues) != 0 {
			t.Fatalf("schema %q: matched=%v issues=%v", schema, matched, issues)
		}
	}
}

type cancelingBuffers struct {
	cancel context.CancelFunc
	reads  int
}

func (b *cancelingBuffers) IsOpen(string) bool { return true }

func (b *cancelingBuffers) ReadFile(string) ([]byte, error) {
	b.reads++
	b.cancel()
	return nil, nil
}

func TestRegistryStopsLoadingOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	bufs := &cancelingBuffers{cancel: cancel}
	reg := NewCache().Registry(ctx, []string{"first.yaml", "second.yaml"}, bufs)
	if reg != nil || bufs.reads != 1 {
		t.Fatalf("canceled registry = %v, read %d files", reg, bufs.reads)
	}
}
