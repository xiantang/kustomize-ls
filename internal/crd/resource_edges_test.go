package crd

import (
	"slices"
	"strings"
	"testing"
)

func TestValidateNumberListRanges(t *testing.T) {
	root := withObjectMeta(&Schema{Properties: map[string]*Schema{
		"weights": {Type: "array", Items: &Schema{Type: "number"}},
		"free":    {},
	}})
	reg := NewRegistry([]*Definition{{GVK: GVK{"example.com", "v1", "Scale"}, Schema: root}})
	doc := []byte(`apiVersion: example.com/v1
kind: Scale
free: 2024-01-01
weights: [1, 0.5, null, false, {bad: 3}, []]
typo: true
`)
	issues, matched := Validate(doc, reg)
	want := []struct {
		token, message string
		code           string
		severity       Severity
	}{
		{"false", "weights[3]: expected number, got boolean", CodeType, Error},
		{"bad", "weights[4]: expected number, got object", CodeType, Error},
		{"weights", "weights[5]: expected number, got array", CodeType, Error},
		{"typo", `unknown field "typo" in Scale (root)`, CodeUnknownField, Warning},
	}
	if !matched || len(issues) != len(want) {
		t.Fatalf("matched=%v issues=%v", matched, issues)
	}
	for i, w := range want {
		got := issues[i]
		if string(doc[got.Start:got.End]) != w.token || got.Message != w.message || got.Code != w.code || got.Severity != w.severity {
			t.Errorf("issue %d = %+v at %q, want %+v", i, got, doc[got.Start:got.End], w)
		}
	}
}

func TestValidateIssueLimitAcrossDocuments(t *testing.T) {
	const header = "apiVersion: example.com/v1\nkind: Widget\n"
	doc := strings.Repeat(header+"wrong: 1\n---\n", maxIssues) + header + "overflow: 2\n"
	issues, matched := Validate([]byte(doc), fixtureRegistry(t))
	if !matched || len(issues) != maxIssues || doc[issues[maxIssues-1].Start:issues[maxIssues-1].End] != "wrong" {
		t.Fatalf("matched=%v, got %d issues, want first %d", matched, len(issues), maxIssues)
	}
}

func TestContextNestedListMapping(t *testing.T) {
	doc, off := at(`groups:
- - settings:
      'it''s': on
      # comment
      mo|de: fast
      size: 2
    other: 1
`)
	ctx, ok := At(doc, off)
	if !ok || ctx.Kind != CtxKey || ctx.Prefix != "mo" || string(doc[ctx.Start:ctx.End]) != "mode" ||
		!slices.Equal(ctx.Path, []string{"groups", "[]", "[]", "settings"}) ||
		!slices.Equal(ctx.Present, []string{"it's", "size"}) {
		t.Fatalf("context = %+v, ok=%v", ctx, ok)
	}
}

func TestContextRejectsInvalidPositions(t *testing.T) {
	for _, text := range []string{"  ke|y: value", "broken\n  key: v|", "# comm|ent", "key: value\r|\n"} {
		doc, off := at(text)
		if ctx, ok := At(doc, off); ok {
			t.Errorf("At(%q) = %+v", text, ctx)
		}
		if ctx, ok := KeyAt(doc, off); ok {
			t.Errorf("KeyAt(%q) = %+v", text, ctx)
		}
	}
	doc := []byte("key: value")
	for _, off := range []int{-1, len(doc) + 1} {
		if _, ok := At(doc, off); ok {
			t.Errorf("At accepted offset %d", off)
		}
		if _, ok := KeyAt(doc, off); ok {
			t.Errorf("KeyAt accepted offset %d", off)
		}
	}
}

func TestRegistryServedVersionsAndPrecedence(t *testing.T) {
	const header = "apiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\n"
	defs := Parse("first.yaml", []byte(header+"spec: {group: example.com}\n---\n"+header+`spec:
  group: example.com
  names: {kind: Widget}
  versions:
    - {name: retired, served: false}
    - {served: true}
    - {name: beta}
    - {name: v1, storage: true}
`))
	if len(defs) != 2 || defs[0].Version != "beta" || defs[1].Version != "v1" {
		t.Fatalf("unexpected served versions: %v", defs)
	}
	dup := &Definition{GVK: defs[1].GVK, Path: "second.yaml"}
	other := &Definition{GVK: GVK{"other.com", "v1", "Widget"}}
	reg := NewRegistry(append(defs, dup, other))
	if reg.Len() != 3 || reg.Lookup("example.com/v1", "Widget") != defs[1] {
		t.Fatal("duplicate replaced or added to first definition")
	}
	if got := reg.Match("example.com", "v1", "Widget"); !slices.Equal(got, defs[1:]) {
		t.Errorf("filtered matches = %v", got)
	}
	if got := reg.Match("", "", "Widget"); !slices.Equal(got, []*Definition{defs[1], defs[0], other}) {
		t.Errorf("storage-first matches = %v", got)
	}
	if len(reg.Match("", "", "")) != 0 {
		t.Error("matched selector without kind")
	}
}

func TestEmptyRegistry(t *testing.T) {
	for _, reg := range []*Registry{nil, {}} {
		if reg.Len() != 0 || reg.Lookup("example.com/v1", "Widget") != nil || len(reg.Match("", "", "Widget")) != 0 {
			t.Errorf("expected empty registry: %+v", reg)
		}
	}
}
