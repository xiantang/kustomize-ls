// Package crd reads CustomResourceDefinitions from local files and uses
// their OpenAPI v3 schemas to complete, describe and validate custom
// resources (and strategic-merge or JSON 6902 patches that target them).
//
// Everything works offline: CRDs come only from files the user configured
// or that a kustomization lists under `crds:`. Nothing is fetched from a
// cluster or URL.
package crd

import (
	"encoding/json"
	"slices"
	"sort"
	"strings"

	yaml "go.yaml.in/yaml/v3"
)

// Schema is the subset of an OpenAPI v3 (structural) schema used for
// completion and validation.
type Schema struct {
	Type        string
	Format      string
	Description string
	Properties  map[string]*Schema
	// order lists Properties keys in source order.
	order []string
	Items *Schema
	// AdditionalProperties is the schema of keys not in Properties, when
	// additionalProperties is a schema. AnyKey is set when additional keys
	// are allowed at all (a schema or `true`).
	AdditionalProperties *Schema
	AnyKey               bool
	Required             []string
	Enum                 []string
	enumString           []bool // preserve YAML scalar types for completion
	PreserveUnknown      bool
	IntOrString          bool
	EmbeddedResource     bool
	// Alternatives are the allOf, anyOf and oneOf branches.
	Alternatives []*Schema
}

// maxSchemaDepth bounds decoding of deeply nested (or aliased) schemas.
const maxSchemaDepth = 64

// decodeSchema converts an openAPIV3Schema YAML node into a Schema.
func decodeSchema(n *yaml.Node, depth int) *Schema {
	n = resolveAlias(n)
	if n == nil || n.Kind != yaml.MappingNode || depth > maxSchemaDepth {
		return nil
	}
	s := &Schema{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i].Value, resolveAlias(n.Content[i+1])
		switch k {
		case "type":
			s.Type = scalar(v)
		case "format":
			s.Format = scalar(v)
		case "description":
			s.Description = scalar(v)
		case "properties":
			if v != nil && v.Kind == yaml.MappingNode {
				s.Properties = map[string]*Schema{}
				for j := 0; j+1 < len(v.Content); j += 2 {
					name := v.Content[j].Value
					if c := decodeSchema(v.Content[j+1], depth+1); c != nil {
						if _, dup := s.Properties[name]; !dup {
							s.order = append(s.order, name)
						}
						s.Properties[name] = c
					}
				}
			}
		case "items":
			s.Items = decodeSchema(v, depth+1)
		case "additionalProperties":
			switch {
			case v != nil && v.Kind == yaml.ScalarNode:
				s.AnyKey = v.Value == "true"
			case v != nil && v.Kind == yaml.MappingNode:
				s.AnyKey = true
				s.AdditionalProperties = decodeSchema(v, depth+1)
			}
		case "required":
			for _, c := range seqItems(v) {
				s.Required = append(s.Required, scalar(c))
			}
		case "enum":
			for _, c := range seqItems(v) {
				if c.Kind == yaml.ScalarNode {
					s.Enum = append(s.Enum, c.Value)
					s.enumString = append(s.enumString, c.ShortTag() == "!!str")
				}
			}
		case "x-kubernetes-preserve-unknown-fields":
			s.PreserveUnknown = scalar(v) == "true"
		case "x-kubernetes-int-or-string":
			s.IntOrString = scalar(v) == "true"
		case "x-kubernetes-embedded-resource":
			s.EmbeddedResource = scalar(v) == "true"
		case "allOf", "anyOf", "oneOf":
			for _, c := range seqItems(v) {
				if a := decodeSchema(c, depth+1); a != nil {
					s.Alternatives = append(s.Alternatives, a)
				}
			}
		}
	}
	return s
}

// Field returns the schema of key name in an object described by s. known
// is false when the schema does not allow the key. A nil schema with known
// true means the key is allowed but not described.
func (s *Schema) Field(name string) (child *Schema, known bool) {
	if s == nil {
		return nil, true
	}
	if c, ok := s.Properties[name]; ok {
		return c, true
	}
	for _, a := range s.Alternatives {
		if c, ok := a.Properties[name]; ok {
			return c, true
		}
	}
	if s.AdditionalProperties != nil {
		return s.AdditionalProperties, true
	}
	if s.open() {
		return nil, true
	}
	return nil, false
}

// open reports whether an object described by s accepts keys it does not
// describe. An object schema without any properties is treated as open,
// which avoids false reports for loosely specified CRDs.
func (s *Schema) open() bool {
	if s == nil || s.PreserveUnknown || s.EmbeddedResource || s.AnyKey {
		return true
	}
	if len(s.Properties) > 0 {
		return false
	}
	for _, a := range s.Alternatives {
		if len(a.Properties) > 0 || a.AdditionalProperties != nil {
			return a.open()
		}
	}
	return true
}

// Elem returns the schema of list items.
func (s *Schema) Elem() *Schema {
	if s == nil {
		return nil
	}
	if s.Items != nil {
		return s.Items
	}
	for _, a := range s.Alternatives {
		if a.Items != nil {
			return a.Items
		}
	}
	return nil
}

// Key is one documented key of an object schema.
type Key struct {
	Name   string
	Schema *Schema
}

// Keys lists the documented keys of an object schema, in source order,
// including keys from allOf/anyOf/oneOf branches.
func (s *Schema) Keys() []Key {
	if s == nil {
		return nil
	}
	seen := map[string]bool{}
	var out []Key
	add := func(x *Schema) {
		for _, name := range x.order {
			if !seen[name] {
				seen[name] = true
				out = append(out, Key{Name: name, Schema: x.Properties[name]})
			}
		}
	}
	add(s)
	for _, a := range s.Alternatives {
		add(a)
	}
	return out
}

// TypeName describes the schema's type for display, e.g. "string",
// "[]object", "map[string]string" or "int-or-string".
func (s *Schema) TypeName() string {
	switch {
	case s == nil:
		return ""
	case s.IntOrString:
		return "int-or-string"
	case s.Type == "array":
		if e := s.Elem(); e != nil && e.TypeName() != "" {
			return "[]" + e.TypeName()
		}
		return "array"
	case s.Type == "object" && len(s.Properties) == 0 && s.AdditionalProperties != nil && s.AdditionalProperties.TypeName() != "":
		return "map[string]" + s.AdditionalProperties.TypeName()
	}
	return s.Type
}

// IsRequired reports whether name is a required key of the object s.
func (s *Schema) IsRequired(name string) bool {
	if s == nil {
		return false
	}
	return slices.Contains(s.Required, name)
}

// Value separates the displayed enum label from its YAML representation.
type Value struct {
	Label, Text string
}

// Values returns enum or boolean completions for a scalar.
func (s *Schema) Values() []Value {
	if s == nil {
		return nil
	}
	if len(s.Enum) > 0 {
		out := make([]Value, len(s.Enum))
		for i, v := range s.Enum {
			text := v
			if s.Type == "string" || s.enumString[i] {
				// Keep ordinary words plain. Use JSON quoting for multiline
				// strings so the edit fits on the current YAML line.
				data, err := yaml.Marshal(v)
				text = strings.TrimSuffix(string(data), "\n")
				if err != nil || strings.Contains(text, "\n") {
					data, _ = json.Marshal(v)
					text = string(data)
				}
			}
			out[i] = Value{Label: v, Text: text}
		}
		return out
	}
	if s.Type == "boolean" {
		return []Value{{"true", "true"}, {"false", "false"}}
	}
	for _, a := range s.Alternatives {
		if v := a.Values(); len(v) > 0 {
			return v
		}
	}
	return nil
}

// AtPath walks keys from s. "[]" (or a list index) steps into list items.
// ok is false when a step is not allowed by the schema; a nil schema with
// ok true means the location is allowed but not described.
func (s *Schema) AtPath(path []string) (*Schema, bool) {
	cur := s
	for _, p := range path {
		if cur == nil {
			return nil, true
		}
		if p == "[]" || (cur.Type == "array" && isIndex(p)) {
			cur = cur.Elem()
			continue
		}
		c, known := cur.Field(p)
		if !known {
			return nil, false
		}
		cur = c
	}
	return cur, true
}

func isIndex(s string) bool {
	if s == "-" {
		return true
	}
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// withObjectMeta returns a copy of a CRD root schema in which apiVersion,
// kind and metadata are described, as the API server implies them.
func withObjectMeta(root *Schema) *Schema {
	if root == nil {
		root = &Schema{Type: "object"}
	}
	cp := *root
	// Implied metadata must not close an otherwise unrestricted schema.
	cp.PreserveUnknown = root.open()
	cp.Properties = make(map[string]*Schema, len(root.Properties)+3)
	for k, v := range root.Properties {
		cp.Properties[k] = v
	}
	var front []string
	for _, k := range []string{"apiVersion", "kind", "metadata"} {
		if _, ok := root.Properties[k]; !ok {
			front = append(front, k)
		}
	}
	cp.order = append(front, root.order...)
	if _, ok := root.Properties["apiVersion"]; !ok {
		cp.Properties["apiVersion"] = &Schema{Type: "string", Description: "APIVersion defines the versioned schema of this representation of an object."}
	}
	if _, ok := root.Properties["kind"]; !ok {
		cp.Properties["kind"] = &Schema{Type: "string", Description: "Kind is a string value representing the REST resource this object represents."}
	}
	if m := root.Properties["metadata"]; m == nil || len(m.Properties) == 0 {
		cp.Properties["metadata"] = objectMeta()
	}
	return &cp
}

func objectMeta() *Schema {
	str := func(d string) *Schema { return &Schema{Type: "string", Description: d} }
	strMap := func(d string) *Schema {
		return &Schema{Type: "object", Description: d, AnyKey: true, AdditionalProperties: &Schema{Type: "string"}}
	}
	open := func(t, d string) *Schema { return &Schema{Type: t, Description: d, PreserveUnknown: true} }
	m := &Schema{
		Type:        "object",
		Description: "Standard object's metadata.",
		Properties: map[string]*Schema{
			"name":                       str("Name must be unique within a namespace."),
			"generateName":               str("Optional prefix used by the server to generate a unique name."),
			"namespace":                  str("Namespace defines the space within which each name must be unique."),
			"labels":                     strMap("Map of string keys and values that can be used to organize and categorize objects."),
			"annotations":                strMap("Unstructured key value map stored with a resource."),
			"finalizers":                 {Type: "array", Description: "Must be empty before the object is deleted from the registry.", Items: &Schema{Type: "string"}},
			"ownerReferences":            {Type: "array", Description: "List of objects depended by this object.", Items: open("object", "")},
			"uid":                        str("UID is the unique in time and space value for this object."),
			"resourceVersion":            str("An opaque value that represents the internal version of this object."),
			"generation":                 {Type: "integer", Description: "A sequence number representing a specific generation of the desired state."},
			"creationTimestamp":          str("Time when this object was created."),
			"deletionTimestamp":          str("Time at which this resource will be deleted."),
			"deletionGracePeriodSeconds": {Type: "integer", Description: "Seconds allowed for this object to gracefully terminate."},
			"selfLink":                   str("Deprecated."),
			"managedFields":              {Type: "array", Description: "Maps workflow-id and version to the set of fields that are managed by that workflow.", Items: open("object", "")},
		},
	}
	for k := range m.Properties {
		m.order = append(m.order, k)
	}
	sort.Strings(m.order)
	// Put the commonly edited keys first.
	head := []string{"name", "namespace", "labels", "annotations"}
	rest := m.order[:0:0]
	for _, k := range m.order {
		if !slices.Contains(head, k) {
			rest = append(rest, k)
		}
	}
	m.order = append(head, rest...)
	return m
}

func resolveAlias(n *yaml.Node) *yaml.Node {
	for i := 0; n != nil && n.Kind == yaml.AliasNode && i < 32; i++ {
		n = n.Alias
	}
	return n
}

func scalar(n *yaml.Node) string {
	n = resolveAlias(n)
	if n == nil || n.Kind != yaml.ScalarNode {
		return ""
	}
	return n.Value
}

func seqItems(n *yaml.Node) []*yaml.Node {
	n = resolveAlias(n)
	if n == nil || n.Kind != yaml.SequenceNode {
		return nil
	}
	return n.Content
}

func mappingValue(n *yaml.Node, key string) *yaml.Node {
	n = resolveAlias(n)
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return resolveAlias(n.Content[i+1])
		}
	}
	return nil
}

// FirstLine returns the first sentence-ish line of a description, for
// completion details.
func FirstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 120 {
		s = s[:117] + "…"
	}
	return s
}
