package lsp

import (
	"path/filepath"
	"testing"

	"go.lsp.dev/protocol"
	lspuri "go.lsp.dev/uri"
)

func TestDiagnosticsRapidReopen(t *testing.T) {
	s := New("test", nil)
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "kustomization.yaml")
	u := fileURI(path)
	client := &recordingClient{diags: map[string][]protocol.Diagnostic{}, count: map[string]int{}}
	published := make(map[lspuri.URI]string)
	open := func() {
		t.Helper()
		if err := s.DidOpen(ctx, &protocol.DidOpenTextDocumentParams{TextDocument: protocol.TextDocumentItem{URI: u, Version: 1, Text: "resources: [absent.yaml]\n"}}); err != nil {
			t.Fatal(err)
		}
	}
	closeDoc := func() {
		t.Helper()
		if err := s.DidClose(ctx, &protocol.DidCloseTextDocumentParams{TextDocument: protocol.TextDocumentIdentifier{URI: u}}); err != nil {
			t.Fatal(err)
		}
	}
	open()
	s.publishDiagnostics(ctx, client, published)
	s.publishDiagnostics(ctx, client, published)
	if client.count[path] != 1 || len(client.diags[path]) != 1 {
		t.Fatalf("initial diagnostics: %+v", client)
	}
	// No diagnostics pass between close and reopen. The editor resets its version.
	closeDoc()
	open()
	s.publishDiagnostics(ctx, client, published)
	if client.count[path] != 2 || len(client.diags[path]) != 1 {
		t.Fatalf("reopen diagnostics: %+v", client)
	}
	closeDoc()
	s.publishDiagnostics(ctx, client, published)
	if client.count[path] != 3 || len(client.diags[path]) != 0 {
		t.Fatalf("closed diagnostics: %+v", client)
	}
}
