package kustomize

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	yaml "go.yaml.in/yaml/v3"
)

// fluxGroup is the API group of Flux Kustomization objects.
const fluxGroup = "kustomize.toolkit.fluxcd.io"

// generatorGroup is the API group of Flux ArtifactGenerator objects.
const generatorGroup = "source.extensions.fluxcd.io"

// IsFluxCandidate reports whether content may contain a Flux Kustomization
// or ArtifactGenerator. It is a cheap prefilter run before parsing
// arbitrary YAML files.
func IsFluxCandidate(content []byte) bool {
	return bytes.Contains(content, []byte(fluxGroup)) || HasArtifactGenerator(content)
}

// HasArtifactGenerator reports whether content may contain a Flux
// ArtifactGenerator.
func HasArtifactGenerator(content []byte) bool {
	return bytes.Contains(content, []byte(generatorGroup)) && bytes.Contains(content, []byte("ArtifactGenerator"))
}

// SourceRef is the spec.sourceRef of a Flux Kustomization. Namespace
// defaults to the Kustomization's own namespace.
type SourceRef struct {
	Kind, Name, Namespace string
}

// Artifact is one entry of an ArtifactGenerator's spec.artifacts: the
// ExternalArtifact Name/Namespace it produces and how it is assembled.
type Artifact struct {
	Name, Namespace string
	Copies          []Copy
}

// Copy is a directory copy rule of an artifact, `from: "@alias/Dir/**"`,
// `to: "@artifact/Dest/"`: the tree under Dir of Source lands under Dest
// in the artifact. Dir and Dest are slash-separated, without leading or
// trailing slashes; "" is the root. Other copy forms (single files, other
// globs) are not recorded.
type Copy struct {
	Source    SourceRef
	Dir, Dest string
}

// IsYAML reports whether path has a YAML file extension.
func IsYAML(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	return ext == ".yaml" || ext == ".yml"
}

// IsFluxFile reports whether the file at path, with content, holds Flux
// Kustomization objects that kustomize-ls understands: a YAML file that is
// not a kustomization file and passes IsFluxCandidate.
func IsFluxFile(path string, content []byte) bool {
	return !IsKustomizationFile(path) && IsYAML(path) && IsFluxCandidate(content)
}

// ParseAny parses path's content with the parser that fits the file: Parse
// for kustomization files, ParseFlux for YAML files that may hold Flux
// Kustomizations. For any other file it returns nil, nil.
func ParseAny(path string, content []byte) (*File, error) {
	switch {
	case IsKustomizationFile(path):
		return Parse(content)
	case IsFluxFile(path, content):
		return ParseFlux(content)
	}
	return nil, nil
}

// ParseFlux parses every YAML document in content and records the path
// references of the Flux Kustomization objects
// (apiVersion kustomize.toolkit.fluxcd.io/*, kind Kustomization) among
// them: spec.path and spec.components. Other documents are ignored.
// Malformed YAML returns an error; ParseFlux never panics.
func ParseFlux(content []byte) (*File, error) {
	return parseFlux(content, yaml.NewDecoder)
}

func parseFlux(content []byte, newDecoder func(io.Reader) *yaml.Decoder) (f *File, err error) {
	defer func() {
		if r := recover(); r != nil {
			f, err = nil, fmt.Errorf("yaml parser panic: %v", r)
		}
	}()

	f = &File{}
	b := &builder{content: content, lines: lineStarts(content), f: f}
	dec := newDecoder(bytes.NewReader(content))
	for {
		var doc yaml.Node
		if err := dec.Decode(&doc); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, err
		}
		root := &doc
		if root.Kind == yaml.DocumentNode {
			if len(root.Content) == 0 {
				continue
			}
			root = root.Content[0]
		}
		if isKind(root, generatorGroup, "ArtifactGenerator") {
			f.Artifacts = append(f.Artifacts, artifactsOf(root)...)
			continue
		}
		if !isKind(root, fluxGroup, "Kustomization") {
			continue
		}
		first := len(f.Refs)
		spec := mappingValue(root, "spec")
		path := mappingValue(spec, "path")
		b.add(FieldFluxPath, path, "")
		base := ""
		if path != nil && path.Kind == yaml.ScalarNode {
			base = path.Value
		}
		for _, item := range items(mappingValue(spec, "components")) {
			if b.add(FieldFluxComponents, item, "") {
				f.Refs[len(f.Refs)-1].Base = base
			}
		}
		src := sourceRefOf(mappingValue(spec, "sourceRef"), namespaceOf(root))
		for i := first; i < len(f.Refs); i++ {
			f.Refs[i].Source = src
		}
	}
	sort.SliceStable(f.Refs, func(i, j int) bool { return f.Refs[i].Start < f.Refs[j].Start })
	return f, nil
}

func isKind(root *yaml.Node, group, kind string) bool {
	if root == nil || root.Kind != yaml.MappingNode {
		return false
	}
	return strings.HasPrefix(scalar(mappingValue(root, "apiVersion")), group+"/") && scalar(mappingValue(root, "kind")) == kind
}

// scalar returns the value of a scalar node, or "".
func scalar(n *yaml.Node) string {
	if n == nil || n.Kind != yaml.ScalarNode {
		return ""
	}
	return n.Value
}

func namespaceOf(root *yaml.Node) string {
	return scalar(mappingValue(mappingValue(root, "metadata"), "namespace"))
}

func sourceRefOf(n *yaml.Node, defaultNamespace string) SourceRef {
	r := SourceRef{
		Kind:      scalar(mappingValue(n, "kind")),
		Name:      scalar(mappingValue(n, "name")),
		Namespace: scalar(mappingValue(n, "namespace")),
	}
	if r.Namespace == "" {
		r.Namespace = defaultNamespace
	}
	return r
}

// artifactsOf returns the artifacts of an ArtifactGenerator object, with
// the copy rules that are plain directory copies.
func artifactsOf(root *yaml.Node) []Artifact {
	ns := namespaceOf(root)
	spec := mappingValue(root, "spec")
	sources := make(map[string]SourceRef)
	for _, s := range items(mappingValue(spec, "sources")) {
		if alias := scalar(mappingValue(s, "alias")); alias != "" {
			sources[alias] = sourceRefOf(s, ns)
		}
	}
	var out []Artifact
	for _, a := range items(mappingValue(spec, "artifacts")) {
		art := Artifact{Name: scalar(mappingValue(a, "name")), Namespace: ns}
		if art.Name == "" {
			continue
		}
		for _, c := range items(mappingValue(a, "copy")) {
			alias, dir, ok := copyFrom(scalar(mappingValue(c, "from")))
			if !ok {
				continue
			}
			src, known := sources[alias]
			dest, ok := copyTo(scalar(mappingValue(c, "to")))
			if !known || !ok {
				continue
			}
			art.Copies = append(art.Copies, Copy{Source: src, Dir: dir, Dest: dest})
		}
		out = append(out, art)
	}
	return out
}

// copyFrom parses a directory copy source "@alias/dir/**" (or "@alias/**").
func copyFrom(v string) (alias, dir string, ok bool) {
	rest, found := strings.CutPrefix(v, "@")
	if !found {
		return "", "", false
	}
	rest, found = strings.CutSuffix(rest, "/**")
	if !found {
		return "", "", false
	}
	alias, dir, _ = strings.Cut(rest, "/")
	dir, ok = cleanRel(dir)
	if alias == "" || !ok || strings.ContainsAny(dir, "*?[{") {
		return "", "", false
	}
	return alias, dir, true
}

// copyTo parses a copy destination "@artifact/dest/" (or "@artifact/").
func copyTo(v string) (string, bool) {
	rest, found := strings.CutPrefix(v, "@artifact")
	if !found || (rest != "" && rest[0] != '/') {
		return "", false
	}
	if strings.ContainsAny(rest, "*?[{") {
		return "", false
	}
	return cleanRel(rest)
}

// cleanRel cleans a slash path relative to a root: "" is the root itself.
// Paths with ".." segments are rejected.
func cleanRel(p string) (string, bool) {
	if slices.Contains(strings.Split(p, "/"), "..") {
		return "", false
	}
	return strings.TrimPrefix(path.Clean("/"+p), "/"), true
}
