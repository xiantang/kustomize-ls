package kustomize

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	yaml "go.yaml.in/yaml/v3"
)

// Field names a kustomization field that holds path references.
type Field string

// Fields that hold path references.
const (
	// FieldResources items are files or kustomization directories.
	FieldResources Field = "resources"
	// FieldPatches items are mappings; their `path` key names a patch file.
	FieldPatches Field = "patches"
	// FieldPatchesJson6902 items are mappings; their `path` key names a patch file.
	FieldPatchesJson6902 Field = "patchesJson6902"
	// FieldPatchesStrategicMerge items are patch file paths (or inline patches,
	// which are not references and are skipped).
	FieldPatchesStrategicMerge Field = "patchesStrategicMerge"
)

// IsPatch reports whether references in the field must name a file (a patch),
// as opposed to a file or a kustomization directory.
func (f Field) IsPatch() bool {
	return f == FieldPatches || f == FieldPatchesJson6902 || f == FieldPatchesStrategicMerge
}

// Ref is one path reference in a kustomization, e.g. an item of `resources`.
type Ref struct {
	Field Field
	// Value is the decoded scalar value, e.g. "../../base".
	Value string
	// Start and End are the byte offsets of the scalar token in the source,
	// including any surrounding quotes. End is exclusive.
	Start, End int
}

// File is the parsed model of a kustomization file.
type File struct {
	Refs []Ref
}

// RefAt returns the reference whose token contains offset. The end is
// inclusive so a cursor placed just after the token still matches.
func (f *File) RefAt(offset int) (Ref, bool) {
	if f == nil {
		return Ref{}, false
	}
	for _, r := range f.Refs {
		if offset >= r.Start && offset <= r.End {
			return r, true
		}
	}
	return Ref{}, false
}

// Parse parses the first YAML document of a kustomization file. Later
// documents are ignored. An empty document yields an empty File. Malformed
// YAML returns an error; Parse never panics.
func Parse(content []byte) (f *File, err error) {
	defer func() {
		// Defensive: the YAML library must never take the server down.
		if r := recover(); r != nil {
			f, err = nil, fmt.Errorf("yaml parser panic: %v", r)
		}
	}()

	var doc yaml.Node
	dec := yaml.NewDecoder(bytes.NewReader(content))
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return &File{}, nil
		}
		return nil, err
	}

	f = &File{}
	root := &doc
	if root.Kind == yaml.DocumentNode {
		if len(root.Content) == 0 {
			return f, nil
		}
		root = root.Content[0]
	}
	if root.Kind != yaml.MappingNode {
		return f, nil
	}

	lines := lineStarts(content)
	add := func(field Field, n *yaml.Node) {
		if n == nil || n.Kind != yaml.ScalarNode || n.Value == "" {
			return
		}
		if start, end, ok := scalarRange(content, lines, n); ok {
			f.Refs = append(f.Refs, Ref{Field: field, Value: n.Value, Start: start, End: end})
		}
	}
	for i := 0; i+1 < len(root.Content); i += 2 {
		key, val := root.Content[i], root.Content[i+1]
		if key.Kind != yaml.ScalarNode || val.Kind != yaml.SequenceNode {
			continue
		}
		switch field := Field(key.Value); field {
		case FieldResources, FieldPatchesStrategicMerge:
			// Inline strategic-merge patches are block scalars or contain
			// newlines; scalarRange skips block scalars.
			for _, item := range val.Content {
				if !strings.Contains(item.Value, "\n") {
					add(field, item)
				}
			}
		case FieldPatches, FieldPatchesJson6902:
			for _, item := range val.Content {
				add(field, mappingValue(item, "path"))
			}
		}
	}
	return f, nil
}

// mappingValue returns the value node for key in a mapping node, or nil.
func mappingValue(m *yaml.Node, key string) *yaml.Node {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if k := m.Content[i]; k.Kind == yaml.ScalarNode && k.Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

func lineStarts(content []byte) []int {
	starts := []int{0}
	for i, b := range content {
		if b == '\n' {
			starts = append(starts, i+1)
		}
	}
	return starts
}

// scalarRange computes the byte range of a scalar token. yaml.v3 reports a
// 1-based line and a 1-based column counted in runes (verified by tests), and
// for quoted scalars the column points at the opening quote.
func scalarRange(content []byte, lines []int, n *yaml.Node) (start, end int, ok bool) {
	if n.Line < 1 || n.Line > len(lines) || n.Column < 1 {
		return 0, 0, false
	}
	lineStart := lines[n.Line-1]
	lineEnd := len(content)
	if n.Line < len(lines) {
		lineEnd = lines[n.Line] - 1
	}
	line := content[lineStart:lineEnd]
	line = bytes.TrimSuffix(line, []byte("\r"))

	// Advance Column-1 runes into the line.
	col := 0
	for r := 0; r < n.Column-1; r++ {
		if col >= len(line) {
			return 0, 0, false
		}
		_, size := utf8.DecodeRune(line[col:])
		col += size
	}
	rest := line[col:]

	var length int
	// Style is a bit set; Tagged and Flow bits may be combined with others.
	switch {
	case n.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0:
		// Block scalars are not meaningful paths.
		return 0, 0, false
	case n.Style&yaml.SingleQuotedStyle != 0:
		length, ok = quotedLen(rest, '\'')
	case n.Style&yaml.DoubleQuotedStyle != 0:
		length, ok = quotedLen(rest, '"')
	default:
		// Plain scalar: the raw token must equal the value on this line.
		// (A tagged scalar such as `!!str x` starts at its tag and is skipped.)
		if !bytes.HasPrefix(rest, []byte(n.Value)) {
			return 0, 0, false
		}
		length, ok = len(n.Value), true
	}
	if !ok {
		return 0, 0, false
	}
	return lineStart + col, lineStart + col + length, true
}

// quotedLen returns the length of a quoted scalar starting at s[0] == quote,
// including both quotes. A scalar that does not close on this line extends
// to the end of the line.
func quotedLen(s []byte, quote byte) (int, bool) {
	if len(s) == 0 || s[0] != quote {
		return 0, false
	}
	for i := 1; i < len(s); i++ {
		switch {
		case quote == '"' && s[i] == '\\':
			i++ // skip escaped character
		case quote == '\'' && s[i] == '\'' && i+1 < len(s) && s[i+1] == '\'':
			i++ // '' is an escaped single quote
		case s[i] == quote:
			return i + 1, true
		}
	}
	return len(s), true
}
