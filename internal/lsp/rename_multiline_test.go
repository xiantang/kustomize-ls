package lsp

import (
	"os"
	"path/filepath"
	"testing"

	"go.lsp.dev/protocol"
)

func TestRenameFromContinuationLine(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "service.yaml"), []byte("kind: Service\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, root)
	path := filepath.Join(root, "kustomization.yaml")
	h.open(path, 7, "resources: [\"service\\\r\n  .yaml\", other.yaml]\r\n")
	pos := protocol.TextDocumentPositionParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: fileURI(path)},
		Position:     protocol.Position{Line: 1, Character: 4},
	}
	prep, err := h.server.PrepareRename(h.ctx, &protocol.PrepareRenameParams{TextDocumentPositionParams: pos})
	if err != nil {
		t.Fatal(err)
	}
	if ph, ok := prep.(*protocol.PrepareRenamePlaceholder); !ok || ph.Placeholder != "service.yaml" {
		t.Fatalf("expected decoded path, got %#v", prep)
	}
	edit, err := h.server.Rename(h.ctx, &protocol.RenameParams{TextDocumentPositionParams: pos, NewName: "svc,prod.yaml"})
	if err != nil {
		t.Fatal(err)
	}
	if edit == nil || len(edit.DocumentChanges) != 2 {
		t.Fatalf("expected document edit and file rename, got %#v", edit)
	}
	doc := edit.DocumentChanges[0].(*protocol.TextDocumentEdit)
	if len(doc.Edits) != 1 {
		t.Fatalf("unexpected edits: %#v", doc.Edits)
	}
	got := doc.Edits[0].(*protocol.TextEdit)
	want := protocol.Range{Start: protocol.Position{Character: 12}, End: protocol.Position{Line: 1, Character: 8}}
	if got.Range != want || got.NewText != `"svc,prod.yaml"` {
		t.Fatalf("unexpected replacement: %+v", got)
	}
}
