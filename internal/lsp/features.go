package lsp

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"go.lsp.dev/protocol"
	lspuri "go.lsp.dev/uri"

	"github.com/xiantang/kustomize-ls/internal/complete"
	"github.com/xiantang/kustomize-ls/internal/document"
	"github.com/xiantang/kustomize-ls/internal/kustomize"
	"github.com/xiantang/kustomize-ls/internal/resolve"
	"github.com/xiantang/kustomize-ls/internal/uri"
	"github.com/xiantang/kustomize-ls/internal/workspace"
)

// maxHoverReferences bounds the "referenced by" list in a hover.
const maxHoverReferences = 10

// kustomizationAt reads a kustomization buffer and maps an LSP position to a
// byte offset. ok is false for other files and out-of-range positions.
func (s *Server) kustomizationAt(u lspuri.URI, pos protocol.Position) (path string, content []byte, version int32, offset int, ok bool) {
	path, err := uri.ToPath(string(u))
	if err != nil || (!kustomize.IsKustomizationFile(path) && !kustomize.IsYAML(path)) {
		return "", nil, 0, 0, false
	}
	content, version, err = s.read(path)
	if err != nil || (!kustomize.IsKustomizationFile(path) && !kustomize.IsFluxFile(path, content)) {
		return "", nil, 0, 0, false
	}
	offset, ok = document.NewMapper(content).Offset(pos.Line, pos.Character)
	return path, content, version, offset, ok
}

// yamlAt is kustomizationAt for any other YAML file.
func (s *Server) yamlAt(u lspuri.URI, pos protocol.Position) (path string, content []byte, offset int, ok bool) {
	path, err := uri.ToPath(string(u))
	if err != nil || kustomize.IsKustomizationFile(path) {
		return "", nil, 0, false
	}
	if ext := strings.ToLower(filepath.Ext(path)); ext != ".yaml" && ext != ".yml" {
		return "", nil, 0, false
	}
	content, _, err = s.read(path)
	if err != nil {
		return "", nil, 0, false
	}
	offset, ok = document.NewMapper(content).Offset(pos.Line, pos.Character)
	return path, content, offset, ok
}

func toRange(m *document.Mapper, start, end int) protocol.Range {
	sl, sc := m.Position(start)
	el, ec := m.Position(end)
	return protocol.Range{Start: protocol.Position{Line: sl, Character: sc}, End: protocol.Position{Line: el, Character: ec}}
}

// rel renders path relative to dir for display.
func rel(dir, path string) string {
	if r, err := filepath.Rel(dir, path); err == nil {
		return filepath.ToSlash(r)
	}
	return path
}

// Hover describes the entry under the cursor: what it resolves to, or why
// it does not. Elsewhere in a kustomization it lists who references it.
func (s *Server) Hover(ctx context.Context, params *protocol.HoverParams) (*protocol.Hover, error) {
	path, content, version, offset, ok := s.kustomizationAt(params.TextDocument.URI, params.Position)
	if !ok {
		// Any other file: which kustomizations include it?
		p, err := uri.ToPath(string(params.TextDocument.URI))
		if err != nil {
			return nil, nil
		}
		if p, content, offset, ok := s.yamlAt(params.TextDocument.URI, params.Position); ok {
			if h := s.crdHover(ctx, p, content, offset); h != nil {
				return h, nil
			}
		}
		return s.referencedByHover(ctx, p), nil
	}
	if ref, ok := s.refAt(path, version, content, offset); ok {
		dir, _ := workspace.BaseDir(path, ref)
		var b strings.Builder
		r := toRange(document.NewMapper(content), ref.Start, ref.End)
		fmt.Fprintf(&b, "**%s** `%s`\n\n", ref.Field, ref.Value)
		target, err := workspace.Resolve(path, ref, s.store)
		switch {
		case err == nil && kustomize.IsKustomizationFile(target) && (ref.Field.IsKustomizationEdge() || ref.Field.IsFlux()):
			fmt.Fprintf(&b, "→ kustomization `%s`", rel(dir, target))
		case err == nil && ref.Field.IsFlux():
			fmt.Fprintf(&b, "→ directory `%s` (Flux generates a kustomization)", rel(dir, target))
		case errors.Is(err, resolve.ErrNoSourceRoot), errors.Is(err, resolve.ErrNotADir):
			b.WriteString(err.Error())
		case err == nil && ref.Field.MustBeDir():
			fmt.Fprintf(&b, "→ directory `%s`", rel(dir, target))
		case errors.Is(err, resolve.ErrNotFound) && ref.Field.MustBeDir():
			b.WriteString("Directory does not exist yet; kustomize creates it when it pulls charts.")
		case err == nil:
			fmt.Fprintf(&b, "→ file `%s`", rel(dir, target))
		case errors.Is(err, resolve.ErrRemote):
			b.WriteString("Remote reference: not resolved (kustomize-ls works offline).")
		case errors.Is(err, resolve.ErrExternalSource):
			fmt.Fprintf(&b, "Source %s `%s` is not mapped to this repository (no local ArtifactGenerator copy rule covers this path).", ref.Source.Kind, ref.Source.Name)
		case err != nil && ref.Field.IsFlux() && !workspace.LocalSource(ref.Source):
			fmt.Fprintf(&b, "Not found in this repository; source %s `%s` may come from elsewhere.", ref.Source.Kind, ref.Source.Name)
		case errors.Is(err, resolve.ErrNoKustomization):
			b.WriteString("⚠ Directory without a kustomization file.")
		case errors.Is(err, resolve.ErrIsDir):
			b.WriteString("⚠ This is a directory, but the field needs a file.")
		default:
			b.WriteString("⚠ Not found.")
		}
		return markdownHover(b.String(), &r), nil
	}
	return s.referencedByHover(ctx, path), nil
}

// referencedByHover lists the kustomization entries that reference path, or
// returns nil when there are none.
func (s *Server) referencedByHover(ctx context.Context, path string) *protocol.Hover {
	refs := s.workspaceIndex().ReferencesContext(ctx, s.rootsFor(path), path, s.store)
	if len(refs) == 0 {
		return nil
	}
	dir := filepath.Dir(path)
	var b strings.Builder
	fmt.Fprintf(&b, "**Referenced by %d kustomization entr%s**\n\n", len(refs), map[bool]string{true: "y", false: "ies"}[len(refs) == 1])
	for i, r := range refs {
		if i == maxHoverReferences {
			fmt.Fprintf(&b, "- … and %d more\n", len(refs)-i)
			break
		}
		fmt.Fprintf(&b, "- `%s` (%s)\n", rel(dir, r.Kustomization), r.Ref.Field)
	}
	return markdownHover(b.String(), nil)
}

func markdownHover(md string, rng *protocol.Range) *protocol.Hover {
	return &protocol.Hover{
		Contents: &protocol.MarkupContent{Kind: protocol.MarkupKindMarkdown, Value: strings.TrimSpace(md)},
		Range:    rng,
	}
}

// DocumentLink returns a link for every entry that resolves locally.
func (s *Server) DocumentLink(_ context.Context, params *protocol.DocumentLinkParams) ([]protocol.DocumentLink, error) {
	path, err := uri.ToPath(string(params.TextDocument.URI))
	if err != nil || (!kustomize.IsKustomizationFile(path) && !kustomize.IsYAML(path)) {
		return nil, nil
	}
	content, _, err := s.read(path)
	if err != nil {
		return nil, nil
	}
	f, err := kustomize.ParseAny(path, content)
	if err != nil || f == nil {
		return nil, nil
	}
	m := document.NewMapper(content)
	links := []protocol.DocumentLink{}
	for _, r := range f.Refs {
		target, err := workspace.Resolve(path, r, s.store)
		if err != nil {
			continue
		}
		t := lspuri.URI(uri.FromPath(target))
		links = append(links, protocol.DocumentLink{Range: toRange(m, r.Start, r.End), Target: &t})
	}
	return links, nil
}

// Completion proposes files and directories while typing a path field.
func (s *Server) Completion(request context.Context, params *protocol.CompletionParams) (protocol.CompletionResult, error) {
	path, content, _, offset, ok := s.kustomizationAt(params.TextDocument.URI, params.Position)
	if !ok || !kustomize.IsKustomizationFile(path) {
		if path, content, offset, ok := s.yamlAt(params.TextDocument.URI, params.Position); ok {
			if items, _ := s.patchCompletion(request, path, content, offset).(protocol.CompletionItemSlice); len(items) > 0 {
				return items, nil
			}
			return s.crdCompletion(request, path, content, offset), nil
		}
		return nil, nil
	}
	ctx, ok := complete.At(content, offset)
	if !ok {
		return keyCompletion(content, offset), nil
	}
	m := document.NewMapper(content)
	replace := toRange(m, ctx.Start, offset)
	items := protocol.CompletionItemSlice{}
	for _, c := range complete.Candidates(filepath.Dir(path), path, ctx.Prefix) {
		if ctx.Field.MustBeDir() && !c.IsDir {
			continue
		}
		kind, text, sortKey := protocol.CompletionItemKindFile, c.Name, "1"+c.Name
		if c.IsDir {
			kind, text, sortKey = protocol.CompletionItemKindFolder, c.Name+"/", "0"+c.Name
		}
		item := protocol.CompletionItem{
			Label:    text,
			Kind:     kind,
			SortText: protocol.NewOptional(sortKey),
			TextEdit: &protocol.TextEdit{Range: replace, NewText: text},
		}
		items = append(items, item)
	}
	return items, nil
}

// keyCompletion proposes path-valued keys such as "path" while typing a key
// in a list item (e.g. "  - pa" under "patches:"). Accepting one inserts
// "path: " and asks the client to complete again, so the files follow.
func keyCompletion(content []byte, offset int) protocol.CompletionResult {
	ctx, ok := complete.KeyAt(content, offset)
	if !ok {
		return nil
	}
	m := document.NewMapper(content)
	replace := toRange(m, ctx.Start, offset)
	items := protocol.CompletionItemSlice{}
	for _, k := range ctx.Keys {
		// A list value goes on the next lines: "files:\n<indent>  - ".
		text, detail := k.Name+": ", "path to a local file"
		if k.List {
			text, detail = k.Name+":\n"+strings.Repeat(" ", ctx.Column+2)+"- ", "list of local files"
		}
		if ctx.Field.MustBeDir() {
			detail = "local directory"
		}
		items = append(items, protocol.CompletionItem{
			Label:    k.Name,
			Kind:     protocol.CompletionItemKindProperty,
			Detail:   protocol.NewOptional(detail),
			SortText: protocol.NewOptional("0" + k.Name),
			TextEdit: &protocol.TextEdit{Range: replace, NewText: text},
			Command:  protocol.Command{Title: "Complete path", Command: "editor.action.triggerSuggest"},
		})
	}
	return items
}
