package kustomize

import "testing"

func mustParseFlux(t *testing.T, src string) *File {
	t.Helper()
	f, err := ParseFlux([]byte(src))
	if err != nil {
		t.Fatalf("ParseFlux: %v", err)
	}
	return f
}

func TestParseFluxMultiDocument(t *testing.T) {
	src := "apiVersion: v1\n" +
		"kind: Namespace\n" +
		"metadata:\n  name: apps\n" +
		"spec:\n  path: ./not-flux\n" +
		"---\n" +
		"apiVersion: kustomize.toolkit.fluxcd.io/v1\n" +
		"kind: Kustomization\n" +
		"metadata:\n  name: apps\n" +
		"spec:\n" +
		"  path: ./apps/prod\n" +
		"  components:\n    - ../components/monitoring\n    - 'quoted'\n" +
		"---\n" +
		"apiVersion: kustomize.config.k8s.io/v1beta1\n" +
		"kind: Kustomization\n" +
		"resources: [x.yaml]\n" +
		"---\n" +
		"apiVersion: kustomize.toolkit.fluxcd.io/v1beta2\n" +
		"kind: Kustomization\n" +
		"spec:\n  path: \"infra\"   # comment\n"
	f := mustParseFlux(t, src)
	want := []struct {
		field      Field
		value, raw string
		base       string
	}{
		{FieldFluxPath, "./apps/prod", "./apps/prod", ""},
		{FieldFluxComponents, "../components/monitoring", "../components/monitoring", "./apps/prod"},
		{FieldFluxComponents, "quoted", "'quoted'", "./apps/prod"},
		{FieldFluxPath, "infra", `"infra"`, ""},
	}
	if len(f.Refs) != len(want) {
		t.Fatalf("got %d refs, want %d: %+v", len(f.Refs), len(want), f.Refs)
	}
	for i, w := range want {
		r := f.Refs[i]
		if r.Field != w.field || r.Value != w.value || tok(src, r) != w.raw || r.Base != w.base {
			t.Errorf("ref %d = %+v raw %q; want %+v", i, r, tok(src, r), w)
		}
	}
}

func TestParseFluxUnicodeAndFlow(t *testing.T) {
	src := "apiVersion: kustomize.toolkit.fluxcd.io/v1\nkind: Kustomization\nspec: {path: ./日本/😀, components: [é/c]}\n"
	f := mustParseFlux(t, src)
	if len(f.Refs) != 2 || tok(src, f.Refs[0]) != "./日本/😀" || tok(src, f.Refs[1]) != "é/c" {
		t.Fatalf("got %+v", f.Refs)
	}
}

func TestParseFluxEdgeCases(t *testing.T) {
	cases := map[string]string{
		"empty file":     "",
		"empty path":     "apiVersion: kustomize.toolkit.fluxcd.io/v1\nkind: Kustomization\nspec:\n  path: \"\"\n",
		"no spec":        "apiVersion: kustomize.toolkit.fluxcd.io/v1\nkind: Kustomization\n",
		"other kind":     "apiVersion: kustomize.toolkit.fluxcd.io/v1\nkind: Other\nspec:\n  path: ./x\n",
		"other group":    "apiVersion: kustomize.toolkit.fluxcd.io.example/v1\nkind: Kustomization\nspec:\n  path: ./x\n",
		"scalar doc":     "just a string\n",
		"empty document": "---\n---\n",
	}
	for name, src := range cases {
		if f := mustParseFlux(t, src); len(f.Refs) != 0 {
			t.Errorf("%s: got %+v", name, f.Refs)
		}
	}
	if _, err := ParseFlux([]byte("apiVersion: kustomize.toolkit.fluxcd.io/v1\nkind: [unclosed\n")); err == nil {
		t.Error("malformed YAML: want error")
	}
}

func TestParseAny(t *testing.T) {
	flux := []byte("apiVersion: kustomize.toolkit.fluxcd.io/v1\nkind: Kustomization\nspec:\n  path: ./x\n")
	if f, err := ParseAny("/r/apps.yaml", flux); err != nil || f == nil || len(f.Refs) != 1 || f.Refs[0].Field != FieldFluxPath {
		t.Errorf("flux file: %+v, %v", f, err)
	}
	if f, err := ParseAny("/r/apps.yml", flux); err != nil || f == nil {
		t.Errorf(".yml flux file: %+v, %v", f, err)
	}
	if f, _ := ParseAny("/r/notes.txt", flux); f != nil {
		t.Errorf("non-YAML file: %+v", f)
	}
	if f, _ := ParseAny("/r/deploy.yaml", []byte("kind: Deployment\n")); f != nil {
		t.Errorf("plain manifest: %+v", f)
	}
	if f, err := ParseAny("/r/kustomization.yaml", []byte("resources: [a.yaml]\n")); err != nil || f == nil || f.Refs[0].Field != FieldResources {
		t.Errorf("kustomization: %+v, %v", f, err)
	}
}

func TestFluxFieldClassification(t *testing.T) {
	for _, f := range []Field{FieldFluxPath, FieldFluxComponents} {
		if !f.IsFlux() || f.MustBeFile() || f.IsKustomizationEdge() {
			t.Errorf("%s: IsFlux=%v MustBeFile=%v IsKustomizationEdge=%v", f, f.IsFlux(), f.MustBeFile(), f.IsKustomizationEdge())
		}
	}
	if FieldResources.IsFlux() || !FieldResources.IsKustomizationEdge() {
		t.Error("resources misclassified")
	}
}

func TestParseFluxSourceRef(t *testing.T) {
	src := "apiVersion: kustomize.toolkit.fluxcd.io/v1\nkind: Kustomization\nmetadata:\n  name: a\n  namespace: apps\n" +
		"spec:\n  sourceRef:\n    kind: ExternalArtifact\n    name: apps\n  path: ./staging\n  components: [../c]\n" +
		"---\napiVersion: kustomize.toolkit.fluxcd.io/v1\nkind: Kustomization\nmetadata:\n  name: b\n  namespace: apps\n" +
		"spec:\n  sourceRef: {kind: GitRepository, name: repo, namespace: shared}\n  path: ./b\n"
	f := mustParseFlux(t, src)
	want := []SourceRef{{"ExternalArtifact", "apps", "apps"}, {"ExternalArtifact", "apps", "apps"}, {"GitRepository", "repo", "shared"}}
	if len(f.Refs) != len(want) {
		t.Fatalf("refs %+v", f.Refs)
	}
	for i, w := range want {
		if f.Refs[i].Source != w {
			t.Errorf("ref %d source = %+v, want %+v", i, f.Refs[i].Source, w)
		}
	}
}

func TestParseFluxArtifactGenerator(t *testing.T) {
	src := `apiVersion: source.extensions.fluxcd.io/v1beta1
kind: ArtifactGenerator
metadata:
  name: gen
  namespace: flux-system
spec:
  sources:
    - alias: monorepo
      kind: GitRepository
      name: flux-system
    - alias: oci
      kind: OCIRepository
      name: charts
      namespace: other
  artifacts:
    - name: apps
      copy:
        - from: "@monorepo/apps/base/**"
          to: "@artifact/base/"
        - from: "@monorepo/apps/staging/**"
          to: "@artifact/staging"
        - from: "@oci/**"
          to: "@artifact/"
        - from: "@monorepo/apps/*.yaml"
          to: "@artifact/"
        - from: "@monorepo/../x/**"
          to: "@artifact/"
        - from: "@unknown/a/**"
          to: "@artifact/"
        - from: "@monorepo/a/**"
          to: "/elsewhere/"
        - from: "monorepo/a/**"
          to: "@artifact/"
        - from: "@monorepo/a/**"
          to: "@artifact/*/"
    - copy: [{from: "@monorepo/**", to: "@artifact/"}]
`
	f := mustParseFlux(t, src)
	if len(f.Refs) != 0 || len(f.Artifacts) != 1 {
		t.Fatalf("refs %+v artifacts %+v", f.Refs, f.Artifacts)
	}
	a := f.Artifacts[0]
	git := SourceRef{"GitRepository", "flux-system", "flux-system"}
	want := []Copy{
		{git, "apps/base", "base"},
		{git, "apps/staging", "staging"},
		{SourceRef{"OCIRepository", "charts", "other"}, "", ""},
	}
	if a.Name != "apps" || a.Namespace != "flux-system" || len(a.Copies) != len(want) {
		t.Fatalf("artifact %+v", a)
	}
	for i, w := range want {
		if a.Copies[i] != w {
			t.Errorf("copy %d = %+v, want %+v", i, a.Copies[i], w)
		}
	}
	if !IsFluxFile("artifacts.yaml", []byte(src)) {
		t.Error("a file with only an ArtifactGenerator is a Flux file")
	}
}
