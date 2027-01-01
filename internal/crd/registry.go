package crd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"

	yaml "go.yaml.in/yaml/v3"
)

// GVK identifies a custom resource type.
type GVK struct {
	Group, Version, Kind string
}

// APIVersion returns "group/version".
func (g GVK) APIVersion() string { return g.Group + "/" + g.Version }

// Definition is one served version of a CustomResourceDefinition.
type Definition struct {
	GVK
	// Path is the file that defines it.
	Path string
	// Schema is the version's openAPIV3Schema, with apiVersion, kind and
	// metadata filled in.
	Schema *Schema
	// Storage marks the storage version.
	Storage bool
}

// Parse returns the definitions of every CustomResourceDefinition document
// in content (apiextensions.k8s.io v1 or v1beta1). Other documents and
// malformed YAML are ignored; Parse never panics.
func Parse(path string, content []byte) []*Definition {
	return parse(context.Background(), path, content)
}

type decoderFactory func([]byte) func(any) error

func newYAMLDecoder(content []byte) func(any) error {
	return yaml.NewDecoder(bytes.NewReader(content)).Decode
}

func parse(ctx context.Context, path string, content []byte) []*Definition {
	return parseWithDecoder(ctx, path, content, newYAMLDecoder)
}

func parseWithDecoder(ctx context.Context, path string, content []byte, newDecoder decoderFactory) (defs []*Definition) {
	if ctx.Err() != nil || !bytes.Contains(content, []byte("CustomResourceDefinition")) {
		return nil
	}
	defer func() {
		if r := recover(); r != nil {
			defs = nil
		}
	}()
	decode := newDecoder(content)
	for ctx.Err() == nil {
		var doc yaml.Node
		err := decode(&doc)
		if errors.Is(err, io.EOF) || err != nil {
			return defs
		}
		root := &doc
		if root.Kind == yaml.DocumentNode && len(root.Content) > 0 {
			root = root.Content[0]
		}
		defs = append(defs, parseCRD(ctx, path, root)...)
	}
	return nil
}

func parseCRD(ctx context.Context, path string, root *yaml.Node) []*Definition {
	if scalar(mappingValue(root, "kind")) != "CustomResourceDefinition" ||
		!strings.HasPrefix(scalar(mappingValue(root, "apiVersion")), "apiextensions.k8s.io/") {
		return nil
	}
	spec := mappingValue(root, "spec")
	group := scalar(mappingValue(spec, "group"))
	kind := scalar(mappingValue(mappingValue(spec, "names"), "kind"))
	if group == "" || kind == "" {
		return nil
	}
	// v1beta1: one schema for all versions under spec.validation.
	shared := mappingValue(mappingValue(spec, "validation"), "openAPIV3Schema")

	var out []*Definition
	add := func(version string, schemaNode *yaml.Node, storage bool) {
		if ctx.Err() != nil || version == "" {
			return
		}
		if schemaNode == nil {
			schemaNode = shared
		}
		out = append(out, &Definition{
			GVK:     GVK{Group: group, Version: version, Kind: kind},
			Path:    path,
			Schema:  withObjectMeta(decodeSchema(schemaNode, 0)),
			Storage: storage,
		})
	}
	versions := seqItems(mappingValue(spec, "versions"))
	for _, v := range versions {
		if scalar(mappingValue(v, "served")) == "false" {
			continue
		}
		add(scalar(mappingValue(v, "name")),
			mappingValue(mappingValue(v, "schema"), "openAPIV3Schema"),
			scalar(mappingValue(v, "storage")) == "true")
	}
	if len(versions) == 0 {
		add(scalar(mappingValue(spec, "version")), nil, true)
	}
	return out
}

// Registry looks up definitions by type. The zero value and nil are empty
// registries.
type Registry struct {
	defs  []*Definition
	byGVK map[GVK]*Definition
}

// NewRegistry indexes defs. When two definitions share a GVK, the first
// wins.
func NewRegistry(defs []*Definition) *Registry {
	r := &Registry{byGVK: make(map[GVK]*Definition, len(defs))}
	for _, d := range defs {
		if _, dup := r.byGVK[d.GVK]; dup {
			continue
		}
		r.byGVK[d.GVK] = d
		r.defs = append(r.defs, d)
	}
	return r
}

// Len returns the number of definitions.
func (r *Registry) Len() int {
	if r == nil {
		return 0
	}
	return len(r.defs)
}

// Lookup returns the definition of a resource with the given apiVersion
// ("group/version") and kind.
func (r *Registry) Lookup(apiVersion, kind string) *Definition {
	if r == nil {
		return nil
	}
	group, version, ok := strings.Cut(apiVersion, "/")
	if !ok {
		return nil // core types are never CRDs
	}
	return r.byGVK[GVK{Group: group, Version: version, Kind: kind}]
}

// Match returns the definitions matching a patch target selector, where
// empty fields match anything. Kind must be set. When version is empty,
// storage versions come first.
func (r *Registry) Match(group, version, kind string) []*Definition {
	if r == nil || kind == "" {
		return nil
	}
	var storage, other []*Definition
	for _, d := range r.defs {
		if d.Kind != kind || (group != "" && d.Group != group) || (version != "" && d.Version != version) {
			continue
		}
		if d.Storage {
			storage = append(storage, d)
		} else {
			other = append(other, d)
		}
	}
	return append(storage, other...)
}
