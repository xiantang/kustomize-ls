package rename

import "testing"

func TestRenameMultilineQuotedPath(t *testing.T) {
	root := tree(t, map[string]string{
		"kustomization.yaml": "resources:\n  - \"service\\\n    .yaml\" # keep\n  - other.yaml\n",
		"service.yaml":       "kind: Service\n",
	})
	p, err := plan(t, root, "kustomization.yaml", "service.yaml", "svc.yaml")
	if err != nil {
		t.Fatal(err)
	}
	got := apply(t, root, p)["kustomization.yaml"]
	if want := "resources:\n  - \"svc.yaml\" # keep\n  - other.yaml\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
