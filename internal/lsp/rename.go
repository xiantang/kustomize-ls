package lsp

import (
	"context"
	"errors"
	"slices"

	"go.lsp.dev/protocol"
	lspuri "go.lsp.dev/uri"

	"github.com/xiantang/kustomize-ls/internal/document"
	"github.com/xiantang/kustomize-ls/internal/kustomize"
	"github.com/xiantang/kustomize-ls/internal/rename"
	"github.com/xiantang/kustomize-ls/internal/uri"
)

var (
	prepareRename = true
	fileScheme    = "file"
)

// renameRef finds the entry under the cursor for a rename. Unlike
// navigation, it never falls back to an older parse: the edits must apply
// to the current text.
func (s *Server) renameRef(u lspuri.URI, pos protocol.Position) (path string, content []byte, ref kustomize.Ref, ok bool, err error) {
	path, content, _, offset, ok := s.kustomizationAt(u, pos)
	if !ok {
		return "", nil, kustomize.Ref{}, false, nil
	}
	f, perr := kustomize.ParseAny(path, content)
	if perr != nil {
		return "", nil, kustomize.Ref{}, false, errors.New("fix the YAML errors in this file before renaming")
	}
	if f == nil {
		return "", nil, kustomize.Ref{}, false, nil
	}
	ref, ok = f.RefAt(offset)
	return path, content, ref, ok, nil
}

// PrepareRename offers the path of the entry under the cursor.
func (s *Server) PrepareRename(ctx context.Context, params *protocol.PrepareRenameParams) (protocol.PrepareRenameResult, error) {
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
		Placeholder: ref.Value,
	}, nil
}

// Rename moves the file or directory the entry under the cursor names and
// updates every entry in the workspace that refers to it.
func (s *Server) Rename(ctx context.Context, params *protocol.RenameParams) (*protocol.WorkspaceEdit, error) {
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
	plan, err := rename.New(ctx, path, ref, params.NewName, s.rootsFor(path), s.store, s.workspaceIndex())
	if err != nil {
		return nil, err
	}
	changes := s.entryEdits(plan.Files)
	changes = append(changes, &protocol.RenameFile{Kind: "rename", OldURI: s.uriFor(plan.From), NewURI: lspuri.URI(uri.FromPath(plan.To))})
	return &protocol.WorkspaceEdit{DocumentChanges: changes}, nil
}

// entryEdits converts file edits into one document change per source file.
func (s *Server) entryEdits(files []rename.FileEdits) []protocol.DocumentChange {
	var changes []protocol.DocumentChange
	for _, f := range files {
		m := document.NewMapper(f.Content)
		id := protocol.OptionalVersionedTextDocumentIdentifier{TextDocumentIdentifier: protocol.TextDocumentIdentifier{URI: s.uriFor(f.Path)}}
		if d, ok := s.store.Get(f.Path); ok {
			v := d.Version
			id.Version = &v
		}
		tde := &protocol.TextDocumentEdit{TextDocument: id}
		for _, e := range f.Edits {
			tde.Edits = append(tde.Edits, &protocol.TextEdit{Range: toRange(m, e.Start, e.End), NewText: e.NewText})
		}
		changes = append(changes, tde)
	}
	return changes
}

// WillRenameFiles updates kustomization entries before the client moves
// files or directories itself (e.g. from a file explorer). Problems never
// block the move: they only mean no edits for that file.
func (s *Server) WillRenameFiles(ctx context.Context, params *protocol.RenameFilesParams) (*protocol.WorkspaceEdit, error) {
	var batch []rename.Relocation
	var roots []string
	for _, f := range params.Files {
		from, err1 := uri.ToPath(f.OldURI)
		to, err2 := uri.ToPath(f.NewURI)
		if err1 != nil || err2 != nil || from == to {
			continue
		}
		batch = append(batch, rename.Relocation{From: from, To: to})
		for _, root := range s.rootsFor(from) {
			if !slices.Contains(roots, root) {
				roots = append(roots, root)
			}
		}
	}
	changes := s.entryEdits(rename.MoveBatch(ctx, batch, roots, s.store, s.workspaceIndex()))
	if ctx.Err() != nil {
		return nil, protocol.ErrRequestCancelled
	}
	if len(changes) == 0 {
		return nil, nil
	}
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
