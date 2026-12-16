package lsp

import (
	"context"
	"fmt"
	"slices"

	"go.lsp.dev/protocol"
	yaml "go.yaml.in/yaml/v3"

	"github.com/xiantang/kustomize-ls/internal/document"
	"github.com/xiantang/kustomize-ls/internal/kustomize"
	"github.com/xiantang/kustomize-ls/internal/patch"
)

// patchCompletion completes inside a JSON 6902 patch file: operation keys,
// `op` values, and JSON pointer segments from the resources the patch
// targets (found through the kustomizations that reference the file).
func (s *Server) patchCompletion(request context.Context, path string, content []byte, offset int) protocol.CompletionResult {
	ctx, ok := patch.At(content, offset)
	if !ok {
		return nil
	}
	targets, sels := s.patchTargets(request, path)
	if len(targets) == 0 && len(sels) == 0 && !patch.LooksLikeJSONPatch(content) {
		return nil
	}
	m := document.NewMapper(content)
	replace := toRange(m, ctx.Start, offset)
	item := func(label, text, detail string, kind protocol.CompletionItemKind, sortKey string) protocol.CompletionItem {
		it := protocol.CompletionItem{
			Label:    label,
			Kind:     kind,
			SortText: protocol.NewOptional(sortKey),
			TextEdit: &protocol.TextEdit{Range: replace, NewText: text},
		}
		if detail != "" {
			it.Detail = protocol.NewOptional(detail)
		}
		return it
	}
	items := protocol.CompletionItemSlice{}
	switch ctx.Kind {
	case patch.KindKey:
		for i, k := range patch.Keys {
			if !slices.Contains(ctx.Present, k) {
				items = append(items, item(k, k+": ", "JSON patch operation key", protocol.CompletionItemKindProperty, string(rune('0'+i))))
			}
		}
	case patch.KindOp:
		for i, op := range patch.Ops {
			items = append(items, item(op, op, "JSON patch operation", protocol.CompletionItemKindEnumMember, string(rune('0'+i))))
		}
	case patch.KindPointer:
		var lists [][]patch.Child
		for _, doc := range targets {
			if c, ok := patch.Children(doc, ctx.Parent); ok {
				lists = append(lists, c)
			}
		}
		lists = append(lists, s.crdPointerChildren(request, path, sels, ctx.Parent))
		for i, c := range patch.MergeChildren(lists...) {
			text := c.Segment
			if !ctx.Rooted {
				text = "/" + text
			}
			items = append(items, item(c.Segment, text, c.Detail, protocol.CompletionItemKindField, sortIndex(i)))
		}
	}
	return items
}

func sortIndex(i int) string {
	return fmt.Sprintf("%06d", i)
}

// patchTargets returns the resource documents targeted by the patches and
// patchesJson6902 entries that reference path, and their target selectors.
func (s *Server) patchTargets(ctx context.Context, path string) (docs []*yaml.Node, sels []*kustomize.Selector) {
	for _, r := range s.workspaceIndex().ReferencesContext(ctx, s.rootsFor(path), path, s.store) {
		if r.Ref.Field != kustomize.FieldPatches && r.Ref.Field != kustomize.FieldPatchesJson6902 {
			continue
		}
		if r.Ref.Target != nil {
			sels = append(sels, r.Ref.Target)
		}
		docs = append(docs, patch.TargetDocuments(ctx, r.Kustomization, r.Ref.Target, s.store)...)
	}
	return docs, sels
}
