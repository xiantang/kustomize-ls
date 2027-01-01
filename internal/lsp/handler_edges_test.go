package lsp

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"go.lsp.dev/jsonrpc2"
	"go.lsp.dev/protocol"
	lspuri "go.lsp.dev/uri"

	"github.com/xiantang/kustomize-ls/internal/kustomize"
)

func TestBuildArgumentErrors(t *testing.T) {
	s := New("test", nil)
	arg := protocol.LSPAny(`"untitled:buffer"`)
	for _, args := range [][]protocol.LSPAny{nil, {arg, arg}, {arg}, {protocol.LSPAny(`42`)}} {
		out, err := s.ExecuteCommand(t.Context(), &protocol.ExecuteCommandParams{Command: CommandBuild, Arguments: args})
		if out != nil || !errors.Is(err, jsonrpc2.NewError(jsonrpc2.InvalidParams, "")) {
			t.Errorf("build(%s) = %q, %v; want invalid params", args, out, err)
		}
	}
}

func TestUntitledDocumentIgnored(t *testing.T) {
	s, ctx := New("test", nil), t.Context()
	id := protocol.TextDocumentIdentifier{URI: "untitled:buffer"}
	pos := protocol.TextDocumentPositionParams{TextDocument: id}
	for _, err := range []error{
		s.DidOpen(ctx, &protocol.DidOpenTextDocumentParams{TextDocument: protocol.TextDocumentItem{URI: id.URI}}),
		s.DidChange(ctx, &protocol.DidChangeTextDocumentParams{TextDocument: protocol.VersionedTextDocumentIdentifier{URI: id.URI}}),
		s.DidClose(ctx, &protocol.DidCloseTextDocumentParams{TextDocument: id}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(s.store.Paths()) != 0 || len(s.dirty) != 0 {
		t.Fatal("untitled buffer affected diagnostics or document store")
	}
	if got, err := s.Definition(ctx, &protocol.DefinitionParams{TextDocumentPositionParams: pos}); err != nil || got != nil {
		t.Errorf("definition: %v, %v", got, err)
	}
	if got, err := s.Hover(ctx, &protocol.HoverParams{TextDocumentPositionParams: pos}); err != nil || got != nil {
		t.Errorf("hover: %v, %v", got, err)
	}
	if got, err := s.References(ctx, &protocol.ReferenceParams{TextDocumentPositionParams: pos}); err != nil || len(got) != 0 {
		t.Errorf("references: %v, %v", got, err)
	}
	if got, err := s.PrepareRename(ctx, &protocol.PrepareRenameParams{TextDocumentPositionParams: pos}); err != nil || got != nil {
		t.Errorf("prepare rename: %v, %v", got, err)
	}
}

func TestFullSyncRejectsMixedChangesAtomically(t *testing.T) {
	s := New("test", nil)
	path := fixture(t, "basic/base/kustomization.yaml")
	s.store.Open(path, 1, []byte("original"))
	whole := &protocol.TextDocumentContentChangeWholeDocument{Text: "replacement"}
	for _, changes := range [][]protocol.TextDocumentContentChangeEvent{nil, {whole, &protocol.TextDocumentContentChangePartial{Text: "partial"}}} {
		err := s.DidChange(t.Context(), &protocol.DidChangeTextDocumentParams{
			TextDocument:   protocol.VersionedTextDocumentIdentifier{URI: fileURI(path), Version: 2},
			ContentChanges: changes,
		})
		text, version, readErr := s.read(path)
		if err != nil || readErr != nil || version != 1 || string(text) != "original" || len(s.dirty) != 0 {
			t.Fatalf("change %v: %v; read %q v%d, %v; dirty=%d", changes, err, text, version, readErr, len(s.dirty))
		}
	}
}

func TestRenameGuards(t *testing.T) {
	s, ctx := New("test", nil), t.Context()
	path := fixture(t, "basic/base/kustomization.yaml")
	pos := protocol.TextDocumentPositionParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: fileURI(path)},
		Position:     protocol.Position{Line: 1, Character: 4},
	}
	p := &protocol.RenameParams{TextDocumentPositionParams: pos, NewName: "new.yaml"}
	s.store.Open(path, 1, []byte("resources:\n- deployment.yaml\n"))
	if edit, err := s.Rename(ctx, p); edit != nil || err == nil || !strings.Contains(err.Error(), "editor") {
		t.Fatalf("missing rename capability: %v, %v", edit, err)
	}
	s.store.Update(path, 2, []byte("resources:\n- deployment.yaml\nbroken: ["))
	if edit, err := s.Rename(ctx, p); edit != nil || err == nil || !strings.Contains(err.Error(), "YAML") {
		t.Errorf("malformed buffer: %v, %v", edit, err)
	}
	s.store.Update(path, 3, []byte("resources:\n- https://example.invalid/base\n"))
	if got, err := s.PrepareRename(ctx, &protocol.PrepareRenameParams{TextDocumentPositionParams: pos}); got != nil || err == nil || !strings.Contains(err.Error(), "remote") {
		t.Errorf("remote target: %v, %v", got, err)
	}
	batch := &protocol.RenameFilesParams{Files: []protocol.FileRename{{OldURI: "untitled:a", NewURI: string(fileURI(path))}}}
	if got, err := s.WillRenameFiles(ctx, batch); got != nil || err != nil {
		t.Errorf("invalid relocation: %v, %v", got, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if got, err := s.WillRenameFiles(cancelled, batch); got != nil || !errors.Is(err, protocol.ErrRequestCancelled) {
		t.Errorf("cancelled relocation: %v, %v", got, err)
	}
}

func TestUnavailableDocumentQueries(t *testing.T) {
	s, ctx := New("test", nil), t.Context()
	s.roots = []string{fixture(t, "basic")}
	for _, name := range []string{"missing.yaml", "notes.txt", "kustomization.yaml"} {
		path := filepath.Join(s.roots[0], name)
		id := protocol.TextDocumentIdentifier{URI: fileURI(path)}
		pos := protocol.TextDocumentPositionParams{TextDocument: id}
		if name == "kustomization.yaml" {
			s.store.Open(path, 1, []byte("resources: ["))
			pos.Position.Line = 99
		}
		if links, err := s.DocumentLink(ctx, &protocol.DocumentLinkParams{TextDocument: id}); err != nil || len(links) != 0 {
			t.Errorf("%s links: %v, %v", name, links, err)
		}
		if items, err := s.Completion(ctx, &protocol.CompletionParams{TextDocumentPositionParams: pos}); err != nil || items != nil {
			t.Errorf("%s completion: %v, %v", name, items, err)
		}
		if refs, err := s.References(ctx, &protocol.ReferenceParams{TextDocumentPositionParams: pos}); err != nil || len(refs) != 0 {
			t.Errorf("%s references: %v, %v", name, refs, err)
		}
	}
}

func TestHelmDirectoryPaths(t *testing.T) {
	root := fixture(t, "fields/app")
	h := newHarness(t, root)
	path := filepath.Join(root, "kustomization.yaml")
	const prefix = "helmGlobals:\n  chartHome: "
	if got := h.completeAt(path, prefix, 1, 13); len(got) != 2 || got[0] != "configs/@13-13" || got[1] != "crds/@13-13" {
		t.Errorf("directory candidates: %v", got)
	}
	h.change(path, 2, prefix+"configs\n  configHome: missing\n")
	if got := h.hover(path, 1, 15); !strings.Contains(got, "directory `configs`") {
		t.Errorf("existing directory: %q", got)
	}
	if got := h.hover(path, 2, 16); !strings.Contains(got, "kustomize creates it") {
		t.Errorf("missing directory: %q", got)
	}
	items := keyCompletion([]byte("helmGlobals:\n  c"), 16).(protocol.CompletionItemSlice)
	if len(items) != 2 {
		t.Fatalf("helmGlobals keys: %v", items)
	}
	for _, item := range items {
		if detail, _ := item.Detail.Get(); detail != "local directory" {
			t.Errorf("%s detail: %q", item.Label, detail)
		}
	}
}

func TestHoverLimitsReferencesOnlyForDisplay(t *testing.T) {
	root := fixture(t, "fields/app")
	h := newHarness(t, root)
	h.open(filepath.Join(root, "kustomization.yaml"), 1, "configMapGenerator:\n- name: app\n  files:\n"+strings.Repeat("  - app.properties\n", 12))
	path := filepath.Join(root, "app.properties")
	if got := h.references(root, path, 0, 0); len(got) != 12 {
		t.Fatalf("references: %v", got)
	}
	if got := h.hover(path, 0, 0); strings.Count(got, "kustomization.yaml") != 10 || !strings.HasSuffix(got, "… and 2 more") {
		t.Errorf("truncated hover: %q", got)
	}
}

type retryDiagnosticsClient struct {
	protocol.UnimplementedClient
	attempts int
}

func (c *retryDiagnosticsClient) PublishDiagnostics(context.Context, *protocol.PublishDiagnosticsParams) error {
	c.attempts++
	if c.attempts == 1 {
		return errors.New("delivery failed")
	}
	return nil
}

func TestDiagnosticsRetryUntilDelivered(t *testing.T) {
	s := New("test", nil)
	s.store.Open(fixture(t, "basic/base/kustomization.yaml"), 1, []byte("resources: [missing.yaml]"))
	s.store.Open(fixture(t, "basic/base/notes.txt"), 1, []byte("plain text"))
	client := new(retryDiagnosticsClient)
	published := make(map[lspuri.URI]string)
	for i, want := range []int{1, 2, 2} {
		s.publishDiagnostics(t.Context(), client, published)
		if client.attempts != want {
			t.Fatalf("pass %d: %d delivery attempts, want %d", i, client.attempts, want)
		}
	}
}

func TestCRDSchemaBoundaries(t *testing.T) {
	s, ctx := New("test", nil), t.Context()
	s.roots = []string{fixture(t, "crd")}
	path := filepath.Join(s.roots[0], "app/widget.yaml")
	const header = "apiVersion: example.com/v1\nkind: Widget\nspec:\n"
	for _, tail := range []string{"  unknown:\n    x", "  unknown: x", "  size: ", "  # comment"} {
		text := []byte(header + tail)
		if got := s.crdCompletion(ctx, path, text, len(text)); got != nil {
			t.Errorf("%q: unexpected completions %v", tail, got)
		}
	}
	text := []byte(header + "  color: red")
	if h := s.crdHover(ctx, path, text, len(header)+3); h == nil || !strings.Contains(h.Contents.(*protocol.MarkupContent).Value, "One of: `red`, `blue`") {
		t.Errorf("enum hover: %+v", h)
	}
	if h := s.crdHover(ctx, path, text, len(text)-1); h != nil {
		t.Errorf("hover on value: %+v", h)
	}
	sel := []*kustomize.Selector{{Group: "example.com", Version: "v1", Kind: "Widget"}}
	if got := s.crdPointerChildren(ctx, path, sel, "/spec/ports"); len(got) != 1 || got[0].Segment != "-" {
		t.Errorf("array append: %v", got)
	}
	if got := s.crdPointerChildren(ctx, path, sel, "/spec/unknown"); len(got) != 0 {
		t.Errorf("unknown path: %v", got)
	}
	if got := s.crdPointerChildren(ctx, path, nil, "/spec"); len(got) != 0 {
		t.Errorf("untargeted patch: %v", got)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if got := s.crdPointerChildren(cancelled, path, sel, "/spec"); len(got) != 0 {
		t.Errorf("cancelled patch: %v", got)
	}
}
