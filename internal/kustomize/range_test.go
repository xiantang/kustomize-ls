package kustomize

import (
	"testing"

	yaml "go.yaml.in/yaml/v3"
)

func TestScalarRangeRejectsStaleNodes(t *testing.T) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte("key: \"abc\""), &doc); err != nil {
		t.Fatal(err)
	}
	value := doc.Content[0].Content[1]
	for _, text := range []string{"", "key: abc", `key: "unfinished`, `key: "escaped\"`} {
		if start, end, ok := ScalarRange([]byte(text), value); ok {
			t.Errorf("unsafe edit range %d:%d for %q", start, end, text)
		}
	}
	for _, node := range []*yaml.Node{nil, &doc, {Kind: yaml.ScalarNode}} {
		if _, _, ok := ScalarRange([]byte("abc"), node); ok {
			t.Errorf("accepted unpositioned or non-scalar node: %v", node)
		}
	}
}

func TestSkipUnmappableReferences(t *testing.T) {
	src := []byte(`? [resources]
: [ignored.yaml]
configMapGenerator:
  - name: demo
    files: ["key=a\x2eb", "key=valid.txt"]
`)
	f, err := Parse(src)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Refs) != 1 || f.Refs[0].Value != "valid.txt" || string(src[f.Refs[0].Start:f.Refs[0].End]) != "valid.txt" {
		t.Fatalf("expected only the directly editable file path, got %+v", f.Refs)
	}
}
