package crd

import (
	"fmt"
	"testing"
)

func panicOnSecondDocument(calls *int) decoderFactory {
	return func(content []byte) func(any) error {
		decode := newYAMLDecoder(content)
		return func(dst any) error {
			*calls++
			if *calls == 2 {
				panic("YAML decoder fault")
			}
			return decode(dst)
		}
	}
}

func TestParseDecoderPanicDiscardsDefinitions(t *testing.T) {
	content := fmt.Appendf(nil, cacheCRD+"---\n"+cacheCRD, "Widget", "Gadget")
	if defs := Parse("types.yaml", content); len(defs) != 2 || defs[0].Kind != "Widget" {
		t.Fatalf("expected Widget before second document, got %v", defs)
	}
	var calls int
	defs := parseWithDecoder(t.Context(), "types.yaml", content, panicOnSecondDocument(&calls))
	if calls != 2 || defs != nil {
		t.Fatalf("decode calls = %d, definitions after panic = %v", calls, defs)
	}
}

func TestValidateDecoderPanicDiscardsIssuesAndPreservesMatch(t *testing.T) {
	reg := fixtureRegistry(t)
	content := []byte("apiVersion: example.com/v1\nkind: Widget\nunknown: true\n---\nkind: Pod\n")
	if issues, matched := Validate(content, reg); !matched || len(issues) != 1 || issues[0].Code != CodeUnknownField {
		t.Fatalf("expected one unknown field before second document, got %v, matched=%t", issues, matched)
	}
	var calls int
	issues, matched := validateWithDecoder(content, reg, panicOnSecondDocument(&calls))
	if calls != 2 || issues != nil || !matched {
		t.Fatalf("decode calls = %d, issues after panic = %v, matched=%t", calls, issues, matched)
	}
}
