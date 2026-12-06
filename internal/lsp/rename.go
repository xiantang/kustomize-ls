package lsp

import (
	"context"
	"errors"

	"go.lsp.dev/protocol"
	lspuri "go.lsp.dev/uri"

	"github.com/xiantang/kustomize-ls/internal/document"
	"github.com/xiantang/kustomize-ls/internal/kustomize"
	"github.com/xiantang/kustomize-ls/internal/rename"
	"github.com/xiantang/kustomize-ls/internal/uri"
)

var prepareRename = true

// renameRef finds the entry under the cursor for a rename. Unlike
// navigation, it never falls back to an older parse: the edits must apply
// to the current text.
func (s *Server) renameRef(u lspuri.URI, pos protocol.Position) (path string, content []byte, ref kustomize.Ref, ok bool, err error) {
	path, content, _, offset, ok := s.kustomizationAt(u, pos)
	if !ok {
		return "", nil, kustomize.Ref{}, false, nil
	}
	f, perr := kustomize.Parse(content)
	if perr != nil {
		return "", nil, kustomize.Ref{}, false, errors.New("fix the YAML errors in this file before renaming")
	}
	ref, ok = f.RefAt(offset)
	return path, content, ref, ok, nil
}

// PrepareRename offers the path of the entry under the cursor.
func (s *Server) PrepareRename(_ context.Context, params *protocol.PrepareRenameParams) (protocol.PrepareRenameResult, error) {
	path, content, ref, ok, err := s.renameRef(params.TextDocument.URI, params.Position)
	if err != nil || !ok {
		return nil, err
	}
	start, end, err := rename.Placeholder(path, content, ref)
	if err != nil {
		return nil, err
	}
	return &protocol.PrepareRenamePlaceholder{
		Range:       toRange(document.NewMapper(content), start, end),
		Placeholder: string(content[start:end]),
	}, nil
}

// Rename moves the file or directory the entry under the cursor names and
// updates every entry in the workspace that refers to it.
func (s *Server) Rename(_ context.Context, params *protocol.RenameParams) (*protocol.WorkspaceEdit, error) {
	path, _, ref, ok, err := s.renameRef(params.TextDocument.URI, params.Position)
	if err != nil || !ok {
		return nil, err
	}
	s.mu.Lock()
	canRename := s.renameFiles
	s.mu.Unlock()
	if !canRename {
		return nil, errors.New("this editor can't rename files through the language server")
	}
	plan, err := rename.New(path, ref, params.NewName, s.rootsFor(path), s.store, s.workspaceIndex())
	if err != nil {
		return nil, err
	}
	var changes []protocol.DocumentChange
	for _, f := range plan.Files {
		m := document.NewMapper(f.Content)
		edits := make([]protocol.TextDocumentEditElement, len(f.Edits))
		for i, e := range f.Edits {
			edits[i] = &protocol.TextEdit{Range: toRange(m, e.Start, e.End), NewText: e.NewText}
		}
		id := protocol.OptionalVersionedTextDocumentIdentifier{TextDocumentIdentifier: protocol.TextDocumentIdentifier{URI: s.uriFor(f.Path)}}
		if d, ok := s.store.Get(f.Path); ok {
			v := d.Version
			id.Version = &v
		}
		changes = append(changes, &protocol.TextDocumentEdit{TextDocument: id, Edits: edits})
	}
	changes = append(changes, &protocol.RenameFile{Kind: "rename", OldURI: s.uriFor(plan.From), NewURI: lspuri.URI(uri.FromPath(plan.To))})
	return &protocol.WorkspaceEdit{DocumentChanges: changes}, nil
}

// uriFor returns the URI the client used for an open document, or a file
// URI for path.
func (s *Server) uriFor(path string) lspuri.URI {
	s.mu.Lock()
	u, ok := s.uris[path]
	s.mu.Unlock()
	if ok {
		return u
	}
	return lspuri.URI(uri.FromPath(path))
}
