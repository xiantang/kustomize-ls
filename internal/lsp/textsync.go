package lsp

import (
	"context"

	"go.lsp.dev/protocol"

	"github.com/xiantang/kustomize-ls/internal/uri"
)

// DidOpen records the buffer. Non-file URIs (e.g. untitled:) are ignored.
func (s *Server) DidOpen(_ context.Context, params *protocol.DidOpenTextDocumentParams) error {
	path, err := uri.ToPath(string(params.TextDocument.URI))
	if err != nil {
		s.logger.Printf("didOpen: %v", err)
		return nil
	}
	s.store.Open(path, params.TextDocument.Version, []byte(params.TextDocument.Text))
	s.mu.Lock()
	s.uris[path] = params.TextDocument.URI
	s.mu.Unlock()
	s.scheduleDiagnostics()
	return nil
}

// DidChange applies full-document changes. The server advertises full sync,
// so the last whole-document event carries the current text. Changes for an
// older version than the one stored are ignored (handlers run concurrently).
func (s *Server) DidChange(_ context.Context, params *protocol.DidChangeTextDocumentParams) error {
	path, err := uri.ToPath(string(params.TextDocument.URI))
	if err != nil {
		s.logger.Printf("didChange: %v", err)
		return nil
	}
	var text *string
	for _, ev := range params.ContentChanges {
		switch c := ev.(type) {
		case *protocol.TextDocumentContentChangeWholeDocument:
			text = &c.Text
		case *protocol.TextDocumentContentChangePartial:
			// Not requested; a conforming client never sends this with full sync.
			s.logger.Printf("didChange: ignoring incremental change for %s", path)
			return nil
		}
	}
	if text == nil {
		return nil
	}
	if !s.store.Update(path, params.TextDocument.Version, []byte(*text)) {
		s.logger.Printf("didChange: ignoring stale version %d for %s", params.TextDocument.Version, path)
		return nil
	}
	s.scheduleDiagnostics()
	return nil
}

// DidClose forgets the buffer; reads fall back to disk.
func (s *Server) DidClose(_ context.Context, params *protocol.DidCloseTextDocumentParams) error {
	path, err := uri.ToPath(string(params.TextDocument.URI))
	if err != nil {
		return nil
	}
	s.store.Close(path)
	s.mu.Lock()
	delete(s.lastGood, path)
	delete(s.uris, path)
	s.mu.Unlock()
	s.scheduleDiagnostics()
	return nil
}

// DidSave re-checks diagnostics: contents arrive through didChange, but a
// save can change what exists on disk for other buffers.
func (s *Server) DidSave(context.Context, *protocol.DidSaveTextDocumentParams) error {
	s.workspaceIndex().InvalidateFiles() // the save may have created a file
	s.invalidateCRDFiles()
	s.scheduleDiagnostics()
	return nil
}
