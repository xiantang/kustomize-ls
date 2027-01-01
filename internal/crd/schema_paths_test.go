package crd

import (
	"slices"
	"strings"
	"testing"

	yaml "go.yaml.in/yaml/v3"
)

func TestSchemaAlternativePaths(t *testing.T) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(`
type: array
anyOf:
  - {type: string}
  - items:
      type: object
      allOf:
        - properties:
            id: &id {type: integer, format: int64}
            mode: {oneOf: [{type: string}, {enum: ["a\nb", 2]}]}
        - properties:
            id: *id
            labels: {additionalProperties: true}
            template: {x-kubernetes-embedded-resource: true, properties: {id: *id}}
`), &doc); err != nil {
		t.Fatal(err)
	}
	s := decodeSchema(doc.Content[0], 0)
	item := s.Elem()
	if s.TypeName() != "[]object" || item == nil {
		t.Fatalf("array item = %+v", item)
	}
	id, ok := item.Field("id")
	if !ok || id == nil || id.Format != "int64" {
		t.Fatalf("id = %+v, known=%v", id, ok)
	}
	var names []string
	for _, k := range item.Keys() {
		names = append(names, k.Name)
	}
	if !slices.Equal(names, []string{"id", "mode", "labels", "template"}) {
		t.Fatalf("merged keys = %q", names)
	}
	for _, index := range []string{"[]", "0", "12", "-"} {
		if got, ok := s.AtPath([]string{index, "id"}); !ok || got != id {
			t.Errorf("item %q id = %+v, known=%v", index, got, ok)
		}
	}
	if _, ok := s.AtPath([]string{"0", "missing"}); ok {
		t.Error("accepted unknown field in closed item")
	}
	for _, key := range []string{"labels", "template"} {
		if got, ok := item.AtPath([]string{key, "custom", "nested"}); !ok || got != nil {
			t.Errorf("%s: expected unrestricted path, got %+v, %v", key, got, ok)
		}
	}
	mode, _ := item.Field("mode")
	if got := mode.Values(); !slices.Equal(got, []Value{{"a\nb", `"a\nb"`}, {"2", "2"}}) {
		t.Errorf("mode completions = %#v", got)
	}
}

func TestSchemaUnspecified(t *testing.T) {
	var s *Schema
	if child, ok := s.Field("anything"); !ok || child != nil || s.IsRequired("anything") {
		t.Error("unspecified schema should allow optional fields")
	}
	if s.Elem() != nil || s.TypeName() != "" || len(s.Keys()) != 0 || len(s.Values()) != 0 {
		t.Error("unspecified schema provided completion details")
	}
	array := &Schema{Type: "array", Alternatives: []*Schema{{Type: "array"}}}
	if array.Elem() != nil || array.TypeName() != "array" {
		t.Error("array without items inferred an element type")
	}
}

func TestListIndexSyntax(t *testing.T) {
	for _, token := range []string{"", "-1", "1a", "+2", "３", "[]"} {
		if isIndex(token) {
			t.Errorf("accepted %q as numeric index or append", token)
		}
	}
}

func TestFirstLineBoundaries(t *testing.T) {
	full := strings.Repeat("x", 120)
	for _, tc := range []struct{ input, want string }{
		{" \n\t", ""},
		{" \n Summary\n" + full, "Summary"},
		{full, full},
		{full + "x", full[:117] + "…"},
	} {
		if got := FirstLine(tc.input); got != tc.want {
			t.Errorf("FirstLine(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}
}
