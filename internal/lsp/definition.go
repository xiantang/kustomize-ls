package lsp

import (
	"bytes"
	"context"
	"errors"

	"go.lsp.dev/protocol"
	lspuri "go.lsp.dev/uri"

	"github.com/xiantang/kustomize-ls/internal/document"
	"github.com/xiantang/kustomize-ls/internal/kustomize"
	"github.com/xiantang/kustomize-ls/internal/resolve"
	"github.com/xiantang/kustomize-ls/internal/uri"
	"github.com/xiantang/kustomize-ls/internal/workspace"
)

// Definition resolves the path reference under the cursor in a kustomization
// file: a `resources` entry (file or kustomization directory) or a patch file
// reference. Anything that cannot be resolved locally yields a null result, never
// an error, so editors stay quiet.
func (s *Server) Definition(_ context.Context, params *protocol.DefinitionParams) (protocol.DefinitionResult, error) {
	path, err := uri.ToPath(string(params.TextDocument.URI))
	if err != nil || (!kustomize.IsKustomizationFile(path) && !kustomize.IsYAML(path)) {
		return nil, nil
	}

	content, version, err := s.read(path)
	if err != nil {
		s.logger.Printf("definition: read %s: %v", path, err)
		return nil, nil
	}

	offset, ok := document.NewMapper(content).Offset(params.Position.Line, params.Position.Character)
	if !ok {
		return nil, nil
	}

	ref, ok := s.refAt(path, version, content, offset)
	if !ok {
		return nil, nil
	}

	target, err := workspace.Resolve(path, ref, s.store)
	if err != nil {
		if !errors.Is(err, resolve.ErrNotFound) && !errors.Is(err, resolve.ErrRemote) {
			s.logger.Printf("definition: %q: %v", ref.Value, err)
		}
		return nil, nil
	}

	return &protocol.Location{URI: lspuri.URI(uri.FromPath(target))}, nil
}

// read returns the open buffer for path, or the file on disk (version 0).
func (s *Server) read(path string) ([]byte, int32, error) {
	if d, ok := s.store.Get(path); ok {
		return d.Content, d.Version, nil
	}
	b, err := s.store.ReadFile(path)
	return b, 0, err
}

// refAt parses content and finds the reference at offset. If content does not
// parse (the user is mid-edit), it falls back to the last good parse, but only
// for a reference whose source text is byte-for-byte unchanged at the same
// offsets, so it never navigates using stale positions.
func (s *Server) refAt(path string, version int32, content []byte, offset int) (kustomize.Ref, bool) {
	f, err := kustomize.ParseAny(path, content)
	if err == nil && f == nil {
		return kustomize.Ref{}, false
	}
	if err == nil {
		s.mu.Lock()
		if prev, ok := s.lastGood[path]; !ok || version >= prev.version {
			s.lastGood[path] = parsed{version: version, content: content, file: f}
		}
		s.mu.Unlock()
		return f.RefAt(offset)
	}

	s.mu.Lock()
	prev, ok := s.lastGood[path]
	s.mu.Unlock()
	if !ok {
		return kustomize.Ref{}, false
	}
	r, ok := prev.file.RefAt(offset)
	if !ok || r.End > len(content) || !bytes.Equal(content[r.Start:r.End], prev.content[r.Start:r.End]) {
		return kustomize.Ref{}, false
	}
	return r, true
}
