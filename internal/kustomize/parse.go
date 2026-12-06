package kustomize

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"unicode/utf8"

	yaml "go.yaml.in/yaml/v3"
)

// Field names a kustomization field that holds path references.
type Field string

// FieldResources is the `resources` field.
const FieldResources Field = "resources"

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
	for i := 0; i+1 < len(root.Content); i += 2 {
		key, val := root.Content[i], root.Content[i+1]
		if key.Kind != yaml.ScalarNode || Field(key.Value) != FieldResources {
			continue
		}
		if val.Kind != yaml.SequenceNode {
			continue
		}
		for _, item := range val.Content {
			if item.Kind != yaml.ScalarNode || item.Value == "" {
				continue
			}
			start, end, ok := scalarRange(content, lines, item)
			if !ok {
				continue
			}
			f.Refs = append(f.Refs, Ref{Field: FieldResources, Value: item.Value, Start: start, End: end})
		}
	}
	return f, nil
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
