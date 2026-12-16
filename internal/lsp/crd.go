package lsp

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"go.lsp.dev/protocol"

	"github.com/xiantang/kustomize-ls/internal/check"
	"github.com/xiantang/kustomize-ls/internal/crd"
	"github.com/xiantang/kustomize-ls/internal/document"
	"github.com/xiantang/kustomize-ls/internal/kustomize"
	"github.com/xiantang/kustomize-ls/internal/patch"
	"github.com/xiantang/kustomize-ls/internal/workspace"
)

// parseCRDPaths reads the crdPaths setting from initializationOptions or
// didChangeConfiguration settings. Both {"crdPaths": [...]} and
// {"kustomize-ls": {"crdPaths": [...]}} are accepted. ok is false when the
// setting is absent.
func parseCRDPaths(raw []byte) (paths []string, ok bool) {
	if len(raw) == 0 {
		return nil, false
	}
	var v struct {
		CRDPaths *[]string `json:"crdPaths"`
		Nested   *struct {
			CRDPaths *[]string `json:"crdPaths"`
		} `json:"kustomize-ls"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, false
	}
	switch {
	case v.Nested != nil && v.Nested.CRDPaths != nil:
		return *v.Nested.CRDPaths, true
	case v.CRDPaths != nil:
		return *v.CRDPaths, true
	}
	return nil, false
}

// DidChangeConfiguration updates the crdPaths setting.
func (s *Server) DidChangeConfiguration(_ context.Context, params *protocol.DidChangeConfigurationParams) error {
	paths, ok := parseCRDPaths(params.Settings)
	if !ok {
		return nil
	}
	s.mu.Lock()
	s.crdPaths = paths
	s.resetCRDFilesLocked()
	s.mu.Unlock()
	s.logger.Printf("crdPaths: %v", paths)
	s.scheduleDiagnostics()
	return nil
}

// invalidateCRDFiles forgets expanded crdPaths, e.g. after files were
// created or deleted.
func (s *Server) invalidateCRDFiles() {
	s.mu.Lock()
	s.resetCRDFilesLocked()
	s.mu.Unlock()
}

// Swap maps so an expansion started before invalidation can only populate
// the old map. A nil map means file watching is inactive.
func (s *Server) resetCRDFilesLocked() {
	if s.crdExpanded != nil {
		s.crdExpanded = make(map[string][]string)
	}
}

// storeBuffers adapts the document store to crd.Buffers.
type storeBuffers struct{ *document.Store }

func (b storeBuffers) IsOpen(path string) bool {
	_, ok := b.Get(path)
	return ok
}

// A diagnostics pass shares one registry across buffers with the same roots.
// Interactive requests pass nil so edits are visible on the next request.
type crdRegistries map[string]*crd.Registry

// crdRegistry returns the CRDs that apply to a query about path: the files
// matched by crdPaths (relative patterns are interpreted against each
// workspace root) and every file listed under `crds:` in a kustomization of
// the workspace. Earlier files win when two define the same type.
func (s *Server) crdRegistry(ctx context.Context, path string, batch crdRegistries) *crd.Registry {
	roots := s.rootsFor(path)
	key := strings.Join(roots, "\x00")
	if reg := batch[key]; reg != nil {
		return reg
	}
	var files []string
	for _, r := range roots {
		if ctx.Err() != nil {
			return nil
		}
		files = append(files, s.expandCRDPaths(ctx, r)...)
	}
	ix := s.workspaceIndex()
	for _, k := range ix.KustomizationFilesContext(ctx, roots, s.store) {
		if ctx.Err() != nil {
			return nil
		}
		_, f, err := ix.Load(k, s.store)
		if err != nil || f == nil {
			continue
		}
		for _, r := range f.Refs {
			if r.Field != kustomize.FieldCrds {
				continue
			}
			if ctx.Err() != nil {
				return nil
			}
			if t, err := workspace.Resolve(k, r, s.store); err == nil {
				files = append(files, t)
			}
		}
	}
	seen := map[string]bool{}
	files = slices.DeleteFunc(files, func(f string) bool {
		f = filepath.Clean(f)
		dup := seen[f]
		seen[f] = true
		return dup
	})
	reg := s.crdCache.Registry(ctx, files, storeBuffers{s.store})
	if batch != nil && reg != nil {
		batch[key] = reg
	}
	return reg
}

// expandCRDPaths expands crdPaths against root. Results are cached only
// when the client reports file creation and deletion.
func (s *Server) expandCRDPaths(ctx context.Context, root string) []string {
	s.mu.Lock()
	patterns, cache := s.crdPaths, s.crdExpanded
	files, ok := cache[root]
	s.mu.Unlock()
	if len(patterns) == 0 {
		return nil
	}
	if ok {
		return files
	}
	files = crd.Expand(ctx, root, patterns)
	if cache != nil && ctx.Err() == nil {
		s.mu.Lock()
		cache[root] = files
		s.mu.Unlock()
	}
	return files
}

// crdDefinition finds the definition of the resource at the context.
func (s *Server) crdDefinition(req context.Context, path string, ctx crd.Context) *crd.Definition {
	if ctx.ResourceKind == "" || !strings.Contains(ctx.APIVersion, "/") {
		return nil
	}
	return s.crdRegistry(req, path, nil).Lookup(ctx.APIVersion, ctx.ResourceKind)
}

// crdCompletion completes keys and enum values in a custom resource (or a
// strategic-merge patch of one) from its CRD schema.
func (s *Server) crdCompletion(req context.Context, path string, content []byte, offset int) protocol.CompletionResult {
	ctx, ok := crd.At(content, offset)
	if !ok {
		return nil
	}
	def := s.crdDefinition(req, path, ctx)
	if def == nil {
		return nil
	}
	m := document.NewMapper(content)
	replace := toRange(m, ctx.Start, max(ctx.End, offset))
	items := protocol.CompletionItemSlice{}
	switch ctx.Kind {
	case crd.CtxKey:
		obj, ok := def.Schema.AtPath(ctx.Path)
		if !ok || obj == nil {
			return nil
		}
		for i, k := range obj.Keys() {
			if req.Err() != nil {
				return nil
			}
			if slices.Contains(ctx.Present, k.Name) {
				continue
			}
			text := k.Name + ": "
			if t := k.Schema.Type; t == "object" || t == "array" {
				text = k.Name + ":"
			}
			if ctx.End != 0 {
				text = k.Name
			}
			detail := k.Schema.TypeName()
			if obj.IsRequired(k.Name) {
				detail += " (required)"
			}
			it := protocol.CompletionItem{
				Label:    k.Name,
				Kind:     protocol.CompletionItemKindProperty,
				Detail:   protocol.NewOptional(strings.TrimSpace(detail)),
				SortText: protocol.NewOptional(sortIndex(i)),
				TextEdit: &protocol.TextEdit{Range: replace, NewText: text},
			}
			if k.Schema.Description != "" {
				it.Documentation = &protocol.MarkupContent{Kind: protocol.MarkupKindMarkdown, Value: k.Schema.Description}
			}
			items = append(items, it)
		}
	case crd.CtxValue:
		field, ok := def.Schema.AtPath(append(slices.Clone(ctx.Path), ctx.Key))
		if !ok || field == nil {
			return nil
		}
		for i, v := range field.Values() {
			if req.Err() != nil {
				return nil
			}
			items = append(items, protocol.CompletionItem{
				Label:    v.Label,
				Kind:     protocol.CompletionItemKindEnumMember,
				SortText: protocol.NewOptional(sortIndex(i)),
				TextEdit: &protocol.TextEdit{Range: replace, NewText: v.Text},
			})
		}
	}
	if len(items) == 0 {
		return nil
	}
	return items
}

// crdHover describes the key under the cursor in a custom resource.
func (s *Server) crdHover(req context.Context, path string, content []byte, offset int) *protocol.Hover {
	ctx, ok := crd.KeyAt(content, offset)
	if !ok {
		return nil
	}
	def := s.crdDefinition(req, path, ctx)
	if def == nil {
		return nil
	}
	full := append(slices.Clone(ctx.Path), ctx.Key)
	field, known := def.Schema.AtPath(full)
	var b strings.Builder
	fmt.Fprintf(&b, "**%s**", ctx.Key)
	switch {
	case !known:
		fmt.Fprintf(&b, "\n\n⚠ Not a field of %s `%s`.", def.Kind, def.APIVersion())
	case field != nil:
		if t := field.TypeName(); t != "" {
			fmt.Fprintf(&b, " `%s`", t)
		}
		if parent, _ := def.Schema.AtPath(ctx.Path); parent.IsRequired(ctx.Key) {
			b.WriteString(" (required)")
		}
		if field.Description != "" {
			b.WriteString("\n\n" + field.Description)
		}
		if len(field.Enum) > 0 {
			fmt.Fprintf(&b, "\n\nOne of: `%s`", strings.Join(field.Enum, "`, `"))
		}
	}
	fmt.Fprintf(&b, "\n\n%s `%s` · from `%s`", def.Kind, def.APIVersion(), rel(filepath.Dir(path), def.Path))
	r := toRange(document.NewMapper(content), ctx.Start, ctx.End)
	return markdownHover(b.String(), &r)
}

// crdDiagnostics validates custom resources in a YAML file. ok is false
// when no document of the file has a known CRD.
func (s *Server) crdDiagnostics(path string, content []byte, batch crdRegistries) ([]check.Diagnostic, bool) {
	if !kustomize.IsYAML(path) {
		return nil, false
	}
	issues, matched := crd.Validate(content, s.crdRegistry(context.Background(), path, batch))
	if !matched {
		return nil, false
	}
	out := make([]check.Diagnostic, 0, len(issues))
	for _, is := range issues {
		sev := check.Error
		if is.Severity == crd.Warning {
			sev = check.Warning
		}
		out = append(out, check.Diagnostic{Start: is.Start, End: is.End, Severity: sev, Code: is.Code, Message: is.Message})
	}
	return out, true
}

// crdPointerChildren lists JSON pointer segments below parent from the CRD
// schemas of the patch's targets, for JSON 6902 patch completion.
func (s *Server) crdPointerChildren(req context.Context, path string, sels []*kustomize.Selector, parent string) []patch.Child {
	if len(sels) == 0 {
		return nil
	}
	reg := s.crdRegistry(req, path, nil)
	var segs []string
	if parent != "" {
		for seg := range strings.SplitSeq(strings.TrimPrefix(parent, "/"), "/") {
			segs = append(segs, strings.ReplaceAll(strings.ReplaceAll(seg, "~1", "/"), "~0", "~"))
		}
	}
	var out []patch.Child
	for _, sel := range sels {
		if req.Err() != nil {
			return nil
		}
		for _, def := range reg.Match(sel.Group, sel.Version, sel.Kind) {
			obj, ok := def.Schema.AtPath(segs)
			if !ok || obj == nil {
				continue
			}
			if obj.Type == "array" {
				out = append(out, patch.Child{Segment: "-", Detail: "end of list (add)"})
				continue
			}
			for _, k := range obj.Keys() {
				if req.Err() != nil {
					return nil
				}
				out = append(out, patch.Child{Segment: strings.ReplaceAll(strings.ReplaceAll(k.Name, "~", "~0"), "/", "~1"), Detail: k.Schema.TypeName()})
			}
			break // the storage (or first) version is enough
		}
	}
	return out
}
