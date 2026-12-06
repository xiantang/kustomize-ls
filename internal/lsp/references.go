package lsp

import (
	"context"

	"go.lsp.dev/protocol"
	lspuri "go.lsp.dev/uri"

	"github.com/xiantang/kustomize-ls/internal/document"
	"github.com/xiantang/kustomize-ls/internal/kustomize"
	"github.com/xiantang/kustomize-ls/internal/uri"
	"github.com/xiantang/kustomize-ls/internal/workspace"
)

// References lists the kustomization entries that point at the same target.
//
// With the cursor on an entry (a resource or patch path), the target is what
// that entry resolves to: "who else uses deployment.yaml?". Anywhere else in
// a kustomization file, the target is the kustomization itself: "which
// overlays use this base?". Entries are found by scanning the workspace
// roots. An empty result is returned as an empty list, never an error.
func (s *Server) References(_ context.Context, params *protocol.ReferenceParams) ([]protocol.Location, error) {
	path, err := uri.ToPath(string(params.TextDocument.URI))
	if err != nil || !kustomize.IsKustomizationFile(path) {
		return nil, nil
	}
	content, version, err := s.read(path)
	if err != nil {
		return nil, nil
	}

	target := path
	if offset, ok := document.NewMapper(content).Offset(params.Position.Line, params.Position.Character); ok {
		if ref, ok := s.refAt(path, version, content, offset); ok {
			t, err := workspace.Resolve(path, ref, s.store)
			if err != nil {
				return nil, nil // unresolvable entry: nothing can reference it
			}
			target = t
		}
	}

	s.mu.Lock()
	roots := workspace.Roots(s.roots, path)
	s.mu.Unlock()

	refs := workspace.References(roots, target, s.store)
	locs := make([]protocol.Location, 0, len(refs))
	for _, r := range refs {
		m := document.NewMapper(r.Content)
		sl, sc := m.Position(r.Ref.Start)
		el, ec := m.Position(r.Ref.End)
		locs = append(locs, protocol.Location{
			URI: lspuri.URI(uri.FromPath(r.Kustomization)),
			Range: protocol.Range{
				Start: protocol.Position{Line: sl, Character: sc},
				End:   protocol.Position{Line: el, Character: ec},
			},
		})
	}
	return locs, nil
}
