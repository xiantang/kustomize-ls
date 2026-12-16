// Package patch helps edit JSON 6902 patch files (lists of
// `{op, path, value, from}` operations) referenced from a kustomization.
//
// Completion proposes operation keys, `op` values, and JSON pointer
// segments for `path`/`from`, taken from the resources the patch targets.
// The targets are found through the kustomization's `target:` selector and
// its resources (following bases and components), without rendering.
package patch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"

	yaml "go.yaml.in/yaml/v3"

	"github.com/xiantang/kustomize-ls/internal/kustomize"
	"github.com/xiantang/kustomize-ls/internal/workspace"
)

// Keys of a JSON patch operation, and the valid `op` values.
var (
	Keys = []string{"op", "path", "value", "from"}
	Ops  = []string{"add", "remove", "replace", "move", "copy", "test"}
)

// Kind of completion context.
type Kind int

const (
	KindKey     Kind = iota + 1 // typing an operation key
	KindOp                      // typing the value of `op`
	KindPointer                 // typing the value of `path` or `from`
)

// Context describes what is being typed at the cursor.
type Context struct {
	Kind Kind
	// Prefix is the typed text being completed: a key, an op, or the last
	// pointer segment.
	Prefix string
	// Start is the byte offset where Prefix begins; completions replace
	// Start..cursor.
	Start int
	// Parent is, for KindPointer, the pointer up to the segment being typed
	// ("" for the document root). Rooted is false when no "/" was typed yet,
	// so completions must insert the leading "/".
	Parent string
	Rooted bool
	// Present lists the keys the current operation already has (KindKey).
	Present []string
}

var (
	jsonPatchRE = regexp.MustCompile(`(?m)^\s*-\s+(op|path|from|value):`)
	dashRE      = regexp.MustCompile(`^(\s*)-\s`)
	keyTypedRE  = regexp.MustCompile(`^(\s*)(-\s+)?([A-Za-z]*)$`)
	opValueRE   = regexp.MustCompile(`^\s*(?:-\s+)?op:\s+['"]?([A-Za-z]*)$`)
	ptrValueRE  = regexp.MustCompile(`^\s*(?:-\s+)?(?:path|from):\s+['"]?([^'"\s#]*)$`)
	itemKeyRE   = regexp.MustCompile(`^\s*(?:-\s+)?(op|path|value|from):`)
)

// LooksLikeJSONPatch reports whether content looks like a YAML JSON 6902
// patch: a list whose items have op/path/from/value keys.
func LooksLikeJSONPatch(content []byte) bool { return jsonPatchRE.Match(content) }

// At reports the completion context at offset, if any.
func At(content []byte, offset int) (Context, bool) {
	if offset < 0 || offset > len(content) {
		return Context{}, false
	}
	lineStart := bytes.LastIndexByte(content[:offset], '\n') + 1
	line := string(content[lineStart:offset])

	if m := opValueRE.FindStringSubmatch(line); m != nil {
		return Context{Kind: KindOp, Prefix: m[1], Start: offset - len(m[1])}, true
	}
	if m := ptrValueRE.FindStringSubmatch(line); m != nil {
		typed := m[1]
		if !strings.HasPrefix(typed, "/") {
			return Context{Kind: KindPointer, Prefix: typed, Start: offset - len(typed)}, true
		}
		i := strings.LastIndexByte(typed, '/')
		return Context{Kind: KindPointer, Prefix: typed[i+1:], Start: offset - len(typed) + i + 1, Parent: typed[:i], Rooted: true}, true
	}
	if m := keyTypedRE.FindStringSubmatch(line); m != nil {
		lines := strings.Split(string(content), "\n")
		lineNo := strings.Count(string(content[:lineStart]), "\n")
		dashCol, keyCol, ok := itemColumns(lines)
		if !ok {
			return Context{}, false
		}
		indent, hasDash := len(m[1]), m[2] != ""
		if (hasDash && indent != dashCol) || (!hasDash && indent != keyCol) {
			return Context{}, false // e.g. inside a `value:` mapping
		}
		return Context{Kind: KindKey, Prefix: m[3], Start: offset - len(m[3]), Present: presentKeys(lines, lineNo, dashCol)}, true
	}
	return Context{}, false
}

// itemColumns finds the column of the list dashes and of the item keys.
func itemColumns(lines []string) (dashCol, keyCol int, ok bool) {
	for _, l := range lines {
		if m := dashRE.FindStringSubmatch(l); m != nil {
			dashCol = len(m[1])
			rest := strings.TrimLeft(l[dashCol+1:], " ")
			return dashCol, len(l) - len(rest), true
		}
	}
	return 0, 0, false
}

// presentKeys lists the operation keys of the item containing line lineNo.
func presentKeys(lines []string, lineNo, dashCol int) []string {
	isItemStart := func(l string) bool {
		m := dashRE.FindStringSubmatch(l)
		return m != nil && len(m[1]) == dashCol
	}
	start := lineNo
	for start > 0 && !isItemStart(lines[start]) {
		start--
	}
	var keys []string
	for i := start; i < len(lines); i++ {
		if i > start && isItemStart(lines[i]) {
			break
		}
		if i == lineNo {
			continue // the key being typed
		}
		if m := itemKeyRE.FindStringSubmatch(lines[i]); m != nil {
			keys = append(keys, m[1])
		}
	}
	return keys
}

// Child is one JSON pointer segment below a node.
type Child struct {
	Segment string // escaped per RFC 6901
	Detail  string // short preview of the value
}

// Children lists the pointer segments directly below parent in doc. ok is
// false when parent does not exist in doc.
func Children(doc *yaml.Node, parent string) (children []Child, ok bool) {
	n := doc
	if n != nil && n.Kind == yaml.DocumentNode && len(n.Content) > 0 {
		n = n.Content[0]
	}
	if parent != "" {
		for seg := range strings.SplitSeq(strings.TrimPrefix(parent, "/"), "/") {
			n = child(resolveAlias(n), unescape(seg))
			if n == nil {
				return nil, false
			}
		}
	}
	n = resolveAlias(n)
	switch n.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			children = append(children, Child{Segment: escape(n.Content[i].Value), Detail: preview(n.Content[i+1])})
		}
	case yaml.SequenceNode:
		for i, c := range n.Content {
			children = append(children, Child{Segment: strconv.Itoa(i), Detail: preview(c)})
		}
		children = append(children, Child{Segment: "-", Detail: "end of list (add)"})
	}
	return children, true
}

func resolveAlias(n *yaml.Node) *yaml.Node {
	for n != nil && n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	return n
}

func child(n *yaml.Node, seg string) *yaml.Node {
	if n == nil {
		return nil
	}
	switch n.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			if n.Content[i].Value == seg {
				return n.Content[i+1]
			}
		}
	case yaml.SequenceNode:
		if i, err := strconv.Atoi(seg); err == nil && i >= 0 && i < len(n.Content) {
			return n.Content[i]
		}
	}
	return nil
}

func preview(n *yaml.Node) string {
	n = resolveAlias(n)
	switch n.Kind {
	case yaml.MappingNode:
		return "{…}"
	case yaml.SequenceNode:
		return fmt.Sprintf("[%d items]", len(n.Content))
	case yaml.ScalarNode:
		v := n.Value
		if len(v) > 40 {
			v = v[:37] + "…"
		}
		return strings.ReplaceAll(v, "\n", " ")
	}
	return ""
}

func escape(s string) string { return strings.ReplaceAll(strings.ReplaceAll(s, "~", "~0"), "/", "~1") }
func unescape(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "~1", "/"), "~0", "~")
}

// maxTargetFiles bounds the kustomizations visited to find targets.
const maxTargetFiles = 1_000

// TargetDocuments returns the resource documents, reachable from the
// kustomization through resources/bases/components, that sel matches.
func TargetDocuments(ctx context.Context, kustomization string, sel *kustomize.Selector, fsys workspace.FS) []*yaml.Node {
	if sel == nil {
		return nil
	}
	var out []*yaml.Node
	queue := []string{kustomization}
	seen := map[string]bool{}
	for len(queue) > 0 && len(seen) < maxTargetFiles {
		if ctx.Err() != nil {
			return nil
		}
		k := queue[0]
		queue = queue[1:]
		if seen[k] {
			continue
		}
		seen[k] = true
		content, err := fsys.ReadFile(k)
		if err != nil {
			continue
		}
		f, err := kustomize.Parse(content)
		if err != nil {
			continue
		}
		for _, r := range f.Refs {
			if ctx.Err() != nil {
				return nil
			}
			if !r.Field.IsKustomizationEdge() || r.Field == kustomize.FieldGenerators || r.Field == kustomize.FieldTransformers || r.Field == kustomize.FieldValidators {
				continue
			}
			target, err := workspace.Resolve(k, r, fsys)
			if err != nil {
				continue
			}
			if kustomize.IsKustomizationFile(target) {
				queue = append(queue, target)
				continue
			}
			if seen[target] {
				continue
			}
			seen[target] = true
			data, err := fsys.ReadFile(target)
			if err != nil {
				continue
			}
			for _, doc := range documents(data) {
				if Matches(doc, sel) {
					out = append(out, doc)
				}
			}
		}
	}
	return out
}

func documents(data []byte) []*yaml.Node {
	var out []*yaml.Node
	dec := yaml.NewDecoder(bytes.NewReader(data))
	for {
		var doc yaml.Node
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) || err != nil {
			return out
		}
		out = append(out, &doc)
	}
}

// Matches reports whether a resource document matches the selector, with
// Kustomize semantics: empty fields match anything; name and namespace are
// anchored regular expressions.
func Matches(doc *yaml.Node, sel *kustomize.Selector) bool {
	root := doc
	if root.Kind == yaml.DocumentNode && len(root.Content) > 0 {
		root = root.Content[0]
	}
	if root.Kind != yaml.MappingNode {
		return false
	}
	str := func(path ...string) string {
		n := root
		for _, p := range path {
			n = child(n, p)
		}
		if n == nil || n.Kind != yaml.ScalarNode {
			return ""
		}
		return n.Value
	}
	group, version := "", str("apiVersion")
	if g, v, found := strings.Cut(version, "/"); found {
		group, version = g, v
	}
	return (sel.Group == "" || sel.Group == group) &&
		(sel.Version == "" || sel.Version == version) &&
		(sel.Kind == "" || sel.Kind == str("kind")) &&
		matchRE(sel.Name, str("metadata", "name")) &&
		matchRE(sel.Namespace, str("metadata", "namespace"))
}

func matchRE(pattern, s string) bool {
	if pattern == "" {
		return true
	}
	re, err := regexp.Compile("^(?:" + pattern + ")$")
	if err != nil {
		return pattern == s
	}
	return re.MatchString(s)
}

// MergeChildren unions children from several target documents, keeping the
// first detail per segment, in a stable order (document order, then new
// segments from later documents).
func MergeChildren(lists ...[]Child) []Child {
	seen := map[string]bool{}
	var out []Child
	for _, l := range lists {
		for _, c := range l {
			if !seen[c.Segment] {
				seen[c.Segment] = true
				out = append(out, c)
			}
		}
	}
	// Keep "-" last.
	sort.SliceStable(out, func(i, j int) bool { return out[j].Segment == "-" && out[i].Segment != "-" })
	return out
}
