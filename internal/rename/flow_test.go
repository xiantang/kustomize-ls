package rename

import (
	"testing"

	"github.com/xiantang/kustomize-ls/internal/kustomize"
)

func TestRenameFlowSequenceDelimiters(t *testing.T) {
	root := tree(t, map[string]string{
		"kustomization.yaml": "resources: [service.yaml]\n",
		"service.yaml":       "kind: Service\n",
	})
	for _, delimiter := range ",[]{}" {
		name := "svc" + string(delimiter) + "prod.yaml"
		t.Run(name, func(t *testing.T) {
			p, err := plan(t, root, "kustomization.yaml", "service.yaml", name)
			if err != nil {
				t.Fatal(err)
			}
			updated := apply(t, root, p)["kustomization.yaml"]
			f, err := kustomize.Parse([]byte(updated))
			if err != nil {
				t.Fatalf("invalid YAML after rename: %v\n%s", err, updated)
			}
			if len(f.Refs) != 1 || f.Refs[0].Value != name {
				t.Fatalf("expected one resource %q, got %q", name, updated)
			}
		})
	}
}

func TestRenameKeyedGeneratorFlowSequence(t *testing.T) {
	for _, tc := range []struct{ original, want string }{
		{"key=service.yaml", `"key=svc,prod.yaml"`},
		{`"key=service.yaml"`, `"key=svc,prod.yaml"`},
		{"'key=service.yaml'", "'key=svc,prod.yaml'"},
	} {
		t.Run(tc.original, func(t *testing.T) {
			const prefix = "configMapGenerator:\n- name: config\n  files: ["
			root := tree(t, map[string]string{
				"kustomization.yaml": prefix + tc.original + "]\n",
				"service.yaml":       "kind: Service\n",
			})
			p, err := plan(t, root, "kustomization.yaml", "service.yaml", "svc,prod.yaml")
			if err != nil {
				t.Fatal(err)
			}
			updated := apply(t, root, p)["kustomization.yaml"]
			if want := prefix + tc.want + "]\n"; updated != want {
				t.Fatalf("got %q, want %q", updated, want)
			}
			f, err := kustomize.Parse([]byte(updated))
			if err != nil {
				t.Fatal(err)
			}
			if len(f.Refs) != 1 || f.Refs[0].Value != "svc,prod.yaml" {
				t.Fatalf("unexpected references: %+v", f.Refs)
			}
			ref := f.Refs[0]
			if got := updated[ref.Start:ref.End]; got != ref.Value {
				t.Fatalf("navigation range covers %q, want %q", got, ref.Value)
			}
		})
	}
}
