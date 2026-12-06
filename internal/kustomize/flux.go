package kustomize

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strings"

	yaml "go.yaml.in/yaml/v3"
)

// fluxGroup is the API group of Flux Kustomization objects.
const fluxGroup = "kustomize.toolkit.fluxcd.io"

// IsFluxCandidate reports whether content may contain a Flux Kustomization.
// It is a cheap prefilter run before parsing arbitrary YAML files.
func IsFluxCandidate(content []byte) bool {
	return bytes.Contains(content, []byte(fluxGroup))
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
func ParseFlux(content []byte) (f *File, err error) {
	defer func() {
		if r := recover(); r != nil {
			f, err = nil, fmt.Errorf("yaml parser panic: %v", r)
		}
	}()

	f = &File{}
	b := &builder{content: content, lines: lineStarts(content), f: f}
	dec := yaml.NewDecoder(bytes.NewReader(content))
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
		if !isFluxKustomization(root) {
			continue
		}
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
	}
	sort.SliceStable(f.Refs, func(i, j int) bool { return f.Refs[i].Start < f.Refs[j].Start })
	return f, nil
}

func isFluxKustomization(root *yaml.Node) bool {
	if root == nil || root.Kind != yaml.MappingNode {
		return false
	}
	api, kind := mappingValue(root, "apiVersion"), mappingValue(root, "kind")
	if api == nil || kind == nil || api.Kind != yaml.ScalarNode || kind.Kind != yaml.ScalarNode {
		return false
	}
	return strings.HasPrefix(api.Value, fluxGroup+"/") && kind.Value == "Kustomization"
}
