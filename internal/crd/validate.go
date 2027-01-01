package crd

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	yaml "go.yaml.in/yaml/v3"

	"github.com/xiantang/kustomize-ls/internal/kustomize"
)

// Severity of an issue.
type Severity int

const (
	Error Severity = iota + 1
	Warning
)

// Issue codes.
const (
	CodeUnknownField = "crd-unknown-field"
	CodeType         = "crd-type"
	CodeEnum         = "crd-enum"
)

// Issue is a schema violation at a byte range.
type Issue struct {
	Start, End int
	Severity   Severity
	Code       string
	Message    string
}

// maxIssues bounds the issues reported for one file.
const maxIssues = 200

// Validate checks every document of content whose apiVersion and kind match
// a definition in reg. matched reports whether any document did. Required
// fields are not checked, because the file may be a partial patch.
// Strategic-merge directives ($patch, $setElementOrder/..., ...) are
// skipped. Malformed YAML yields no issues.
func Validate(content []byte, reg *Registry) (issues []Issue, matched bool) {
	return validateWithDecoder(content, reg, newYAMLDecoder)
}

func validateWithDecoder(content []byte, reg *Registry, newDecoder decoderFactory) (issues []Issue, matched bool) {
	if reg.Len() == 0 {
		return nil, false
	}
	defer func() {
		if r := recover(); r != nil {
			issues = nil
		}
	}()
	v := &validator{content: content}
	decode := newDecoder(content)
	for {
		var doc yaml.Node
		err := decode(&doc)
		if errors.Is(err, io.EOF) || err != nil {
			return v.issues, matched
		}
		root := &doc
		if root.Kind == yaml.DocumentNode && len(root.Content) > 0 {
			root = root.Content[0]
		}
		def := reg.Lookup(scalar(mappingValue(root, "apiVersion")), scalar(mappingValue(root, "kind")))
		if def == nil {
			continue
		}
		matched = true
		v.kind = def.Kind
		v.walk(root, def.Schema, nil, span{})
	}
}

type span struct{ start, end int }

type validator struct {
	content []byte
	kind    string
	issues  []Issue
}

func (v *validator) add(at span, sev Severity, code, msg string) {
	if len(v.issues) >= maxIssues || at.end <= at.start {
		return
	}
	v.issues = append(v.issues, Issue{Start: at.start, End: at.end, Severity: sev, Code: code, Message: msg})
}

// rangeOf returns the range of a scalar node, or fallback for collections
// and nodes whose position is unknown.
func (v *validator) rangeOf(n *yaml.Node, fallback span) span {
	if s, e, ok := kustomize.ScalarRange(v.content, n); ok {
		return span{s, e}
	}
	return fallback
}

func (v *validator) walk(n *yaml.Node, s *Schema, path []string, at span) {
	n = resolveAlias(n)
	if n == nil || s == nil {
		return
	}
	if want, ok := typeMatches(n, s); !ok {
		v.add(v.rangeOf(n, at), Error, CodeType, fmt.Sprintf("%s: expected %s, got %s", display(path), want, nodeType(n)))
		return
	}
	switch n.Kind {
	case yaml.ScalarNode:
		if len(s.Enum) > 0 && n.ShortTag() != "!!null" && !slices.Contains(s.Enum, n.Value) {
			v.add(v.rangeOf(n, at), Error, CodeEnum, fmt.Sprintf("%s: %q is not one of %s", display(path), n.Value, strings.Join(s.Enum, ", ")))
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, val := n.Content[i], n.Content[i+1]
			name := k.Value
			if strings.HasPrefix(name, "$") {
				continue // strategic-merge patch directive
			}
			keyAt := v.rangeOf(k, at)
			child, known := s.Field(name)
			if !known {
				v.add(keyAt, Warning, CodeUnknownField, fmt.Sprintf("unknown field %q in %s %s", name, v.kind, display(path)))
				continue
			}
			v.walk(val, child, append(path, name), keyAt)
		}
	case yaml.SequenceNode:
		elem := s.Elem()
		for i, item := range n.Content {
			v.walk(item, elem, append(path, fmt.Sprintf("[%d]", i)), v.rangeOf(firstScalar(item), at))
		}
	}
}

// firstScalar returns the first key (or the scalar itself) of a list item,
// to anchor issues about it.
func firstScalar(n *yaml.Node) *yaml.Node {
	n = resolveAlias(n)
	if n != nil && n.Kind == yaml.MappingNode && len(n.Content) > 0 {
		return n.Content[0]
	}
	return n
}

func display(path []string) string {
	if len(path) == 0 {
		return "(root)"
	}
	var b strings.Builder
	for i, p := range path {
		if i > 0 && !strings.HasPrefix(p, "[") {
			b.WriteByte('.')
		}
		b.WriteString(p)
	}
	return b.String()
}

func nodeType(n *yaml.Node) string {
	switch n.Kind {
	case yaml.MappingNode:
		return "object"
	case yaml.SequenceNode:
		return "array"
	}
	switch n.ShortTag() {
	case "!!str":
		return "string"
	case "!!int":
		return "integer"
	case "!!float":
		return "number"
	case "!!bool":
		return "boolean"
	case "!!null":
		return "null"
	}
	return "scalar"
}

// typeMatches reports whether n has the type s requires. Null is always
// accepted (Kubernetes drops nulls on apply).
func typeMatches(n *yaml.Node, s *Schema) (want string, ok bool) {
	got := nodeType(n)
	if got == "null" {
		return "", true
	}
	if s.IntOrString {
		return "integer or string", got == "integer" || got == "string"
	}
	switch s.Type {
	case "":
		return "", true
	case "number":
		return "number", got == "number" || got == "integer"
	default:
		return s.Type, got == s.Type
	}
}
