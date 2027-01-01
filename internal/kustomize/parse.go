package kustomize

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"unicode/utf8"

	yaml "go.yaml.in/yaml/v3"
)

// Field names a kustomization field that holds path references.
type Field string

// Fields that hold path references, with the YAML shape each one uses.
const (
	// Lists whose items are files or kustomization directories.
	FieldResources    Field = "resources"
	FieldBases        Field = "bases" // deprecated alias of resources
	FieldComponents   Field = "components"
	FieldGenerators   Field = "generators"   // items may also be inline config
	FieldTransformers Field = "transformers" // items may also be inline config
	FieldValidators   Field = "validators"   // items may also be inline config

	// Lists whose items are files.
	FieldCrds                  Field = "crds"
	FieldConfigurations        Field = "configurations"
	FieldPatchesStrategicMerge Field = "patchesStrategicMerge" // items may also be inline patches

	// Lists of mappings whose `path` key is a file.
	FieldPatches         Field = "patches"
	FieldPatchesJson6902 Field = "patchesJson6902"
	FieldReplacements    Field = "replacements"

	// Generators: `files` ("path" or "key=path"), `envs` and `env` are files.
	FieldConfigMapGenerator Field = "configMapGenerator"
	FieldSecretGenerator    Field = "secretGenerator"

	// Helm charts: `valuesFile` and `additionalValuesFiles` are files.
	FieldHelmCharts Field = "helmCharts"

	// A mapping whose `path` key is an OpenAPI schema file.
	FieldOpenAPI Field = "openapi"

	// A mapping whose `chartHome` and `configHome` keys are directories.
	// Kustomize creates them when it pulls charts, so they may not exist yet.
	FieldHelmGlobals Field = "helmGlobals"

	// Flux kustomize.toolkit.fluxcd.io Kustomization objects (see flux.go).
	// spec.path names a directory relative to the source root;
	// spec.components items are relative to spec.path.
	FieldFluxPath       Field = "spec.path"
	FieldFluxComponents Field = "spec.components"
)

// IsFlux reports whether the field belongs to a Flux Kustomization object
// rather than a kustomization file.
func (f Field) IsFlux() bool { return f == FieldFluxPath || f == FieldFluxComponents }

// MustBeFile reports whether references in the field must name a file. The
// others (resources, bases, components, generators, transformers,
// validators, and the Flux fields) may also name a directory.
func (f Field) MustBeFile() bool {
	switch f {
	case FieldResources, FieldBases, FieldComponents, FieldGenerators, FieldTransformers, FieldValidators,
		FieldFluxPath, FieldFluxComponents, FieldHelmGlobals:
		return false
	}
	return true
}

// IsKustomizationEdge reports whether a reference in the field can include
// another kustomization, forming an edge in the kustomization graph. Flux
// fields are not edges: Flux applies a kustomization, it doesn't include it
// in a kustomize build.
func (f Field) IsKustomizationEdge() bool { return !f.MustBeFile() && !f.MustBeDir() && !f.IsFlux() }

// MustBeDir reports whether references in the field name a plain directory
// (not a kustomization).
func (f Field) MustBeDir() bool { return f == FieldHelmGlobals }

// Ref is one path reference in a kustomization, e.g. an item of `resources`.
type Ref struct {
	Field Field
	// Value is the decoded path, e.g. "../../base".
	Value string
	// Start and End are the byte offsets of the scalar token in the source,
	// including any surrounding quotes, or just the path for key=path.
	// End is exclusive.
	Start, End int
	// KeyedFile holds the complete key=path scalar for generator files.
	// Navigation uses the path alone, but quoting must cover the whole item.
	KeyedFile *Span
	// Target is the `target:` selector of a patches/patchesJson6902 entry,
	// if it has one.
	Target *Selector
	// Base is, for FieldFluxComponents, the spec.path of the same Flux
	// object, which the component paths are relative to.
	Base string
	// Source is, for Flux fields, the spec.sourceRef of the Flux object.
	Source SourceRef
}

// Selector is a patch target selector. Name and Namespace are regular
// expressions in Kustomize; empty fields match anything.
type Selector struct {
	Group, Version, Kind, Name, Namespace string
}

func selectorOf(n *yaml.Node) *Selector {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	get := func(k string) string {
		if v := mappingValue(n, k); v != nil && v.Kind == yaml.ScalarNode {
			return v.Value
		}
		return ""
	}
	return &Selector{Group: get("group"), Version: get("version"), Kind: get("kind"), Name: get("name"), Namespace: get("namespace")}
}

// Span is a range of source text with its decoded value.
type Span struct {
	Value      string
	Start, End int
}

// File is the parsed model of a kustomization file.
type File struct {
	Refs []Ref
	// DuplicateKeys are top-level keys that repeat an earlier key. yaml.v3
	// accepts them, but Kustomize rejects the file.
	DuplicateKeys []Span
	// Artifacts are the artifacts declared by Flux ArtifactGenerator
	// objects in the file (only set by ParseFlux).
	Artifacts []Artifact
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
func Parse(content []byte) (*File, error) {
	return parse(content, yaml.NewDecoder)
}

func parse(content []byte, newDecoder func(io.Reader) *yaml.Decoder) (f *File, err error) {
	defer func() {
		// Defensive: the YAML library must never take the server down.
		if r := recover(); r != nil {
			f, err = nil, fmt.Errorf("yaml parser panic: %v", r)
		}
	}()

	var doc yaml.Node
	dec := newDecoder(bytes.NewReader(content))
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

	b := &builder{content: content, lines: lineStarts(content), f: f}
	add, addList := b.add, b.addList
	lines := b.lines

	seenKeys := make(map[string]bool)
	for i := 0; i+1 < len(root.Content); i += 2 {
		key, val := root.Content[i], root.Content[i+1]
		if key.Kind != yaml.ScalarNode {
			continue
		}
		if seenKeys[key.Value] {
			if start, end, ok := scalarRange(content, lines, key); ok {
				f.DuplicateKeys = append(f.DuplicateKeys, Span{Value: key.Value, Start: start, End: end})
			}
		}
		seenKeys[key.Value] = true
		switch field := Field(key.Value); field {
		case FieldResources, FieldBases, FieldComponents, FieldGenerators, FieldTransformers, FieldValidators,
			FieldCrds, FieldConfigurations, FieldPatchesStrategicMerge:
			addList(field, val, false)
		case FieldPatches, FieldPatchesJson6902, FieldReplacements:
			for _, item := range items(val) {
				n := len(f.Refs)
				add(field, mappingValue(item, "path"), "")
				if len(f.Refs) > n && field != FieldReplacements {
					f.Refs[n].Target = selectorOf(mappingValue(item, "target"))
				}
			}
		case FieldConfigMapGenerator, FieldSecretGenerator:
			for _, item := range items(val) {
				addList(field, mappingValue(item, "files"), true)
				addList(field, mappingValue(item, "envs"), false)
				add(field, mappingValue(item, "env"), "")
			}
		case FieldHelmCharts:
			for _, item := range items(val) {
				add(field, mappingValue(item, "valuesFile"), "")
				addList(field, mappingValue(item, "additionalValuesFiles"), false)
			}
		case FieldOpenAPI:
			add(field, mappingValue(val, "path"), "")
		case FieldHelmGlobals:
			add(field, mappingValue(val, "chartHome"), "")
			add(field, mappingValue(val, "configHome"), "")
		}
	}
	sort.SliceStable(f.Refs, func(i, j int) bool { return f.Refs[i].Start < f.Refs[j].Start })
	return f, nil
}

// builder collects Refs with exact source ranges from YAML nodes of one
// content buffer. Both the kustomization and the Flux parser use it.
type builder struct {
	content []byte
	lines   []int
	f       *File
}

// add records scalar n as a reference. part, if non-empty, is the portion of
// n's value that is the path (for "key=path" entries). It returns whether a
// Ref was added.
func (b *builder) add(field Field, n *yaml.Node, part string) bool {
	if n == nil || n.Kind != yaml.ScalarNode || n.Value == "" || strings.Contains(n.Value, "\n") {
		// Multi-line values are inline content, not paths.
		return false
	}
	start, end, ok := scalarRange(b.content, b.lines, n)
	if !ok {
		return false
	}
	ref := Ref{Field: field, Value: n.Value, Start: start, End: end}
	if part != "" && part != n.Value {
		idx := bytes.LastIndex(b.content[start:end], []byte(part))
		if idx < 0 {
			return false // escaped in the source; can't map the range exactly
		}
		ref.KeyedFile = &Span{Value: n.Value, Start: start, End: end}
		ref.Start, ref.End, ref.Value = start+idx, start+idx+len(part), part
	}
	b.f.Refs = append(b.f.Refs, ref)
	return true
}

// addList records every scalar item of a sequence node. With keyValue, items
// of the form "key=path" contribute only their path.
func (b *builder) addList(field Field, list *yaml.Node, keyValue bool) {
	if list == nil || list.Kind != yaml.SequenceNode {
		return
	}
	for _, item := range list.Content {
		part := ""
		if keyValue {
			if _, after, found := strings.Cut(item.Value, "="); found {
				part = after
				if part == "" {
					continue
				}
			}
		}
		b.add(field, item, part)
	}
}

// items returns the items of a sequence node, or nil.
func items(n *yaml.Node) []*yaml.Node {
	if n == nil || n.Kind != yaml.SequenceNode {
		return nil
	}
	return n.Content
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
	// yaml.v3 consumes the initial UTF-8 BOM before counting columns.
	// Keep offsets relative to the original buffer for navigation and edits.
	if bytes.HasPrefix(content, []byte("\ufeff")) {
		starts[0] = len("\ufeff")
	}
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
	start = lineStart + col

	var length int
	// Style is a bit set; Tagged and Flow bits may be combined with others.
	switch {
	case n.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0:
		// Block scalars are not meaningful paths.
		return 0, 0, false
	case n.Style&yaml.SingleQuotedStyle != 0:
		length, ok = quotedLen(content[start:], '\'')
	case n.Style&yaml.DoubleQuotedStyle != 0:
		length, ok = quotedLen(content[start:], '"')
	default:
		// Plain scalar: the raw token must equal the value on this line.
		// (A tagged scalar such as `!!str x` starts at its tag and is skipped.)
		if !bytes.HasPrefix(line[col:], []byte(n.Value)) {
			return 0, 0, false
		}
		length, ok = len(n.Value), true
	}
	if !ok {
		return 0, 0, false
	}
	return start, start + length, true
}

// quotedLen returns the length of a quoted scalar starting at s[0] == quote,
// including both quotes. YAML can fold a multiline token into a single
// path, so only a closing quote marks a safe end for edits.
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
	return 0, false
}

// ScalarRange returns the byte range of the scalar token n in content,
// including quotes. ok is false for block scalars and nodes whose position
// cannot be mapped back to the source.
func ScalarRange(content []byte, n *yaml.Node) (start, end int, ok bool) {
	if n == nil || n.Kind != yaml.ScalarNode {
		return 0, 0, false
	}
	return scalarRange(content, lineStarts(content), n)
}
