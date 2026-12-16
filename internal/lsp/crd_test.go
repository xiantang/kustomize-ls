package lsp

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.lsp.dev/protocol"
	lspuri "go.lsp.dev/uri"
)

// completeAt opens path with text and returns "newText@start-end" for each
// completion item at the position.
func (h *harness) completeAt(path, text string, line, char uint32) []string {
	h.t.Helper()
	h.open(path, 1, text)
	res, err := h.server.Completion(h.ctx, &protocol.CompletionParams{TextDocumentPositionParams: protocol.TextDocumentPositionParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: fileURI(path)},
		Position:     protocol.Position{Line: line, Character: char},
	}})
	if err != nil {
		h.t.Fatal(err)
	}
	items, _ := res.(protocol.CompletionItemSlice)
	var out []string
	for _, it := range items {
		te := it.TextEdit.(*protocol.TextEdit)
		out = append(out, fmt.Sprintf("%s@%d-%d", te.NewText, te.Range.Start.Character, te.Range.End.Character))
	}
	return out
}

// TestCRDFromKustomization uses the CRD listed under `crds:` in the
// fixture's kustomization.
func TestCRDFromKustomization(t *testing.T) {
	root := fixture(t, "crd")
	h := newHarness(t, root)
	widget := filepath.Join(root, "app", "widget.yaml")

	t.Run("key completion", func(t *testing.T) {
		got := h.completeAt(widget, "apiVersion: example.com/v1\nkind: Widget\nspec:\n  size: 1\n  \n", 4, 2)
		want := []string{"color: @2-2", "enabled: @2-2", "ports:@2-2", "selector:@2-2", "extra:@2-2"}
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
		got = h.completeAt(widget, "apiVersion: example.com/v1\nkind: Widget\nspec:\n  ports:\n    - na\n", 4, 8)
		if want := []string{"name: @6-8", "port: @6-8"}; !slices.Equal(got, want) {
			t.Fatalf("list item: got %v, want %v", got, want)
		}
		got = h.completeAt(widget, "apiVersion: example.com/v1\nkind: Widget\nmetadata:\n  na\n", 3, 4)
		if len(got) == 0 || got[0] != "name: @2-4" {
			t.Fatalf("metadata: got %v", got)
		}
		// Another version of the same CRD has another schema.
		got = h.completeAt(widget, "apiVersion: example.com/v1alpha1\nkind: Widget\nspec:\n  \n", 3, 2)
		if want := []string{"legacySize: @2-2"}; !slices.Equal(got, want) {
			t.Fatalf("v1alpha1: got %v, want %v", got, want)
		}
	})

	t.Run("value completion", func(t *testing.T) {
		got := h.completeAt(widget, "apiVersion: example.com/v1\nkind: Widget\nspec:\n  color: b\n", 3, 10)
		if want := []string{"red@9-10", "blue@9-10"}; !slices.Equal(got, want) {
			t.Fatalf("enum: got %v, want %v", got, want)
		}
		got = h.completeAt(widget, "apiVersion: example.com/v1\nkind: Widget\nspec:\n  enabled: \n", 3, 11)
		if want := []string{"true@11-11", "false@11-11"}; !slices.Equal(got, want) {
			t.Fatalf("bool: got %v, want %v", got, want)
		}
	})

	t.Run("unknown kind", func(t *testing.T) {
		if got := h.completeAt(widget, "apiVersion: example.com/v1\nkind: Gizmo\nspec:\n  \n", 3, 2); len(got) != 0 {
			t.Fatalf("got %v", got)
		}
	})

	t.Run("hover", func(t *testing.T) {
		h.open(widget, 1, "apiVersion: example.com/v1\nkind: Widget\nspec:\n  size: 3\n  bogus: 1\n")
		got := h.hover(widget, 3, 3)
		for _, want := range []string{"**size** `integer` (required)", "Number of widget replicas.", "Widget `example.com/v1` · from `../crds/widget.yaml`"} {
			if !strings.Contains(got, want) {
				t.Errorf("hover %q missing %q", got, want)
			}
		}
		if got := h.hover(widget, 4, 3); !strings.Contains(got, "Not a field of Widget") {
			t.Errorf("unknown key hover = %q", got)
		}
	})

	t.Run("diagnostics", func(t *testing.T) {
		h.open(widget, 2, "apiVersion: example.com/v1\nkind: Widget\nspec:\n  size: three\n  colour: red\n")
		d := h.waitDiagnostics(widget, func(d []protocol.Diagnostic) bool { return len(d) == 2 })
		got := diagSummary(d)
		want := []string{
			`3:8-13 crd-type`,
			`4:2-8 crd-unknown-field`,
		}
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
		if msg := string(d[0].Message.(protocol.String)); msg != "spec.size: expected integer, got string" {
			t.Errorf("message = %q", msg)
		}
		h.change(widget, 3, "apiVersion: example.com/v1\nkind: Widget\nspec:\n  size: 3\n")
		h.waitDiagnostics(widget, func(d []protocol.Diagnostic) bool { return len(d) == 0 })
	})

	t.Run("json patch pointers", func(t *testing.T) {
		jp := filepath.Join(root, "app", "json-patch.yaml")
		got := h.completeAt(jp, "- op: replace\n  path: /spec/\n", 1, 14)
		for _, want := range []string{"size@14-14", "color@14-14", "ports@14-14"} {
			if !slices.Contains(got, want) {
				t.Errorf("got %v, missing %s", got, want)
			}
		}
	})
}

func TestCRDPathsSetting(t *testing.T) {
	dir := t.TempDir()
	src, err := os.ReadFile(fixture(t, "crd/crds/widget.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "schemas", "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "schemas", "nested", "widget.yaml"), src, 0o644); err != nil {
		t.Fatal(err)
	}
	res := filepath.Join(dir, "res.yaml")
	text := "apiVersion: example.com/v1\nkind: Widget\nspec:\n  size: 1\n  enabled: true\n  ports: []\n  selector: {}\n  extra: {}\n  co\n"

	// Not configured: no completion.
	h := newHarness(t, dir)
	if got := h.completeAt(res, text, 8, 4); len(got) != 0 {
		t.Fatalf("unconfigured: got %v", got)
	}

	// initializationOptions with a ** glob.
	h = newHarnessWith(t, map[string]any{"crdPaths": []string{"schemas/**/*.yaml"}}, dir)
	if got := h.completeAt(res, text, 8, 4); !slices.Equal(got, []string{"color: @2-4"}) {
		t.Fatalf("initializationOptions: got %v", got)
	}

	// didChangeConfiguration replaces the setting.
	set := func(settings string) {
		t.Helper()
		if err := h.server.DidChangeConfiguration(h.ctx, &protocol.DidChangeConfigurationParams{Settings: protocol.LSPAny(settings)}); err != nil {
			t.Fatal(err)
		}
	}
	set(`{"kustomize-ls":{"crdPaths":[]}}`)
	if got := h.completeAt(res, text, 8, 4); len(got) != 0 {
		t.Fatalf("cleared: got %v", got)
	}
	set(`{"kustomize-ls":{"crdPaths":["` + filepath.ToSlash(filepath.Join(dir, "schemas")) + `"]}}`)
	if got := h.completeAt(res, text, 8, 4); !slices.Equal(got, []string{"color: @2-4"}) {
		t.Fatalf("absolute directory: got %v", got)
	}
	set(`{"unrelated":true}`) // keeps the current setting
	if got := h.completeAt(res, text, 8, 4); len(got) != 1 {
		t.Fatalf("unrelated settings: got %v", got)
	}
}

func TestParseCRDPaths(t *testing.T) {
	tests := []struct {
		in   string
		want []string
		ok   bool
	}{
		{``, nil, false},
		{`null`, nil, false},
		{`{"crdPaths":["a"]}`, []string{"a"}, true},
		{`{"kustomize-ls":{"crdPaths":["b"]},"crdPaths":["a"]}`, []string{"b"}, true},
		{`{"crdPaths":[]}`, []string{}, true},
		{`{"crdPaths":"a"}`, nil, false},
	}
	for _, tt := range tests {
		got, ok := parseCRDPaths([]byte(tt.in))
		if ok != tt.ok || !slices.Equal(got, tt.want) {
			t.Errorf("%s: got %v %v", tt.in, got, ok)
		}
	}
}

func TestCRDEdits(t *testing.T) {
	dir := t.TempDir()
	src, err := os.ReadFile(fixture(t, "crd/crds/widget.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	schema := strings.Replace(string(src), "[red, blue]", `["true", "123", "null", blue]`, 1)
	if err := os.WriteFile(filepath.Join(dir, "schema.yaml"), []byte(schema), 0644); err != nil {
		t.Fatal(err)
	}
	h := newHarnessWith(t, map[string]any{"crdPaths": []string{"schema.yaml"}}, dir)
	path := filepath.Join(dir, "widget.yaml")
	const header = "apiVersion: example.com/v1\nkind: Widget\nspec:\n"
	for _, line := range []string{"  col: red", "  colour: red"} {
		got := h.completeAt(path, header+line, 3, 5)
		want := fmt.Sprintf("color@2-%d", strings.IndexByte(line, ':'))
		if !slices.Contains(got, want) {
			t.Errorf("%q: got %v, missing %q", line, got, want)
		}
	}
	for _, tc := range []struct {
		line        string
		cursor, end uint32
	}{
		{"  color: ", 9, 9},
		{`  color: "t"`, 11, 12},
		{"  color: 't", 11, 11},
		{`  color: "true" # keep`, 11, 15},
		{"  color: blue # keep", 10, 13},
	} {
		got := h.completeAt(path, header+tc.line, 3, tc.cursor)
		var want []string
		for _, value := range []string{`"true"`, `"123"`, `"null"`, "blue"} {
			want = append(want, fmt.Sprintf("%s@9-%d", value, tc.end))
		}
		if !slices.Equal(got, want) {
			t.Errorf("%q: got %v, want %v", tc.line, got, want)
		}
	}
}

func TestCRDExternalEdit(t *testing.T) {
	dir := t.TempDir()
	src, err := os.ReadFile(fixture(t, "crd/crds/widget.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	schema := filepath.Join(dir, "schema.yaml")
	if err := os.WriteFile(schema, src, 0644); err != nil {
		t.Fatal(err)
	}
	h := newHarnessWith(t, map[string]any{"crdPaths": []string{"schema.yaml"}}, dir)
	path := filepath.Join(dir, "widget.yaml")
	h.open(path, 1, "apiVersion: example.com/v1\nkind: Widget\nspec: {color: green}\n")
	h.waitDiagnostics(path, func(d []protocol.Diagnostic) bool { return len(d) == 1 })
	if err := os.WriteFile(schema, []byte(strings.Replace(string(src), "[red, blue]", "[red, blue, green]", 1)), 0644); err != nil {
		t.Fatal(err)
	}
	if err := h.server.DidChangeWatchedFiles(h.ctx, &protocol.DidChangeWatchedFilesParams{
		Changes: []protocol.FileEvent{{URI: fileURI(schema), Type: protocol.FileChangeTypeChanged}},
	}); err != nil {
		t.Fatal(err)
	}
	h.waitDiagnostics(path, func(d []protocol.Diagnostic) bool { return len(d) == 0 })
}

// BenchmarkCRDDiagnostics measures one diagnostics pass across open resources
// in a workspace with 200 kustomizations sharing a CRD.
func BenchmarkCRDDiagnostics(b *testing.B) {
	dir := b.TempDir()
	src, err := os.ReadFile("../../testdata/fixtures/crd/crds/widget.yaml")
	if err != nil {
		b.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "widget.yaml"), src, 0644); err != nil {
		b.Fatal(err)
	}
	for i := range 200 {
		base := filepath.Join(dir, fmt.Sprint(i))
		if err := os.Mkdir(base, 0755); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(base, "kustomization.yaml"), []byte("crds: [../widget.yaml]\n"), 0644); err != nil {
			b.Fatal(err)
		}
	}
	s := New("bench", nil)
	s.roots = []string{dir}
	for i := range 20 {
		s.store.Open(filepath.Join(dir, fmt.Sprintf("res%d.yaml", i)), 1, []byte("apiVersion: example.com/v1\nkind: Widget\nspec: {size: 3}\n"))
	}
	client := &recordingClient{diags: map[string][]protocol.Diagnostic{}, count: map[string]int{}}
	published := map[lspuri.URI]string{}
	for b.Loop() {
		s.publishDiagnostics(b.Context(), client, published)
	}
	if len(published) != 20 {
		b.Fatal(len(published))
	}
}

func TestCanceledCRDExpansionDoesNotPopulateCache(t *testing.T) {
	root := fixture(t, "crd")
	srv := New("test", nil)
	srv.crdPaths = []string{"crds/**/*.yaml"}
	srv.crdExpanded = make(map[string][]string)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got := srv.expandCRDPaths(ctx, root); got != nil || len(srv.crdExpanded) != 0 {
		t.Fatalf("canceled expansion returned %v, cached %v", got, srv.crdExpanded)
	}
	if got := srv.expandCRDPaths(t.Context(), root); !slices.Contains(got, filepath.Join(root, "crds", "widget.yaml")) {
		t.Fatalf("retry lost schema files: %v", got)
	}
}
