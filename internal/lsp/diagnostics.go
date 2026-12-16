package lsp

import (
	"context"
	"fmt"
	"time"

	"go.lsp.dev/protocol"
	lspuri "go.lsp.dev/uri"

	"github.com/xiantang/kustomize-ls/internal/check"
	"github.com/xiantang/kustomize-ls/internal/document"
	"github.com/xiantang/kustomize-ls/internal/kustomize"
)

// diagnosticsDelay coalesces bursts of edits into one check.
const diagnosticsDelay = 75 * time.Millisecond

// scheduleDiagnostics asks the diagnostics worker to re-check open
// kustomization buffers. It never blocks.
func (s *Server) scheduleDiagnostics() {
	select {
	case s.dirty <- struct{}{}:
	default: // a check is already pending
	}
}

// diagnosticsLoop re-checks every open kustomization buffer after changes.
// Any buffer change re-checks all of them, because creating or editing one
// file can fix or break references in another. It runs until done closes.
func (s *Server) diagnosticsLoop(ctx context.Context, client protocol.Client, done <-chan struct{}) {
	published := make(map[lspuri.URI]string) // URI -> fingerprint of last publish
	for {
		select {
		case <-done:
			return
		case <-s.dirty:
		}
		select {
		case <-done:
			return
		case <-time.After(diagnosticsDelay):
		}
		s.publishDiagnostics(ctx, client, published)
	}
}

func (s *Server) publishDiagnostics(ctx context.Context, client protocol.Client, published map[lspuri.URI]string) {
	registries := make(crdRegistries)
	open := make(map[lspuri.URI]bool)
	for _, path := range s.store.Paths() {
		doc, ok := s.store.Get(path)
		if !ok {
			continue
		}
		var issues []check.Diagnostic
		switch {
		case kustomize.IsKustomizationFile(path):
			issues = check.Kustomization(path, doc.Content, s.store, s.workspaceIndex())
		default:
			checked := false
			if kustomize.IsFluxFile(path, doc.Content) {
				issues, checked = check.Flux(path, doc.Content, s.store), true
			}
			if crdIssues, ok := s.crdDiagnostics(path, doc.Content, registries); ok {
				issues, checked = append(issues, crdIssues...), true
			}
			if !checked {
				continue
			}
		}
		u := s.uriFor(path)
		open[u] = true
		diags := toProtocol(doc.Content, issues)
		fp := fmt.Sprint(doc.Session, doc.Version, diags)
		if published[u] == fp {
			continue
		}
		if s.send(ctx, client, u, protocol.NewOptional(doc.Version), diags) {
			published[u] = fp
		}
	}
	// Clear diagnostics of buffers that were closed.
	for u := range published {
		if !open[u] && s.send(ctx, client, u, protocol.Optional[int32]{}, []protocol.Diagnostic{}) {
			delete(published, u)
		}
	}
}

func (s *Server) send(ctx context.Context, client protocol.Client, u lspuri.URI, version protocol.Optional[int32], diags []protocol.Diagnostic) bool {
	err := client.PublishDiagnostics(ctx, &protocol.PublishDiagnosticsParams{URI: u, Version: version, Diagnostics: diags})
	if err != nil {
		s.logger.Printf("publishDiagnostics %s: %v", u, err)
		return false
	}
	return true
}

func toProtocol(content []byte, diags []check.Diagnostic) []protocol.Diagnostic {
	m := document.NewMapper(content)
	out := make([]protocol.Diagnostic, 0, len(diags))
	for _, d := range diags {
		sl, sc := m.Position(d.Start)
		el, ec := m.Position(d.End)
		sev := protocol.DiagnosticSeverityError
		if d.Severity == check.Warning {
			sev = protocol.DiagnosticSeverityWarning
		}
		out = append(out, protocol.Diagnostic{
			Range: protocol.Range{
				Start: protocol.Position{Line: sl, Character: sc},
				End:   protocol.Position{Line: el, Character: ec},
			},
			Severity: sev,
			Code:     protocol.String(d.Code),
			Source:   protocol.NewOptional(Name),
			Message:  protocol.String(d.Message),
		})
	}
	return out
}
