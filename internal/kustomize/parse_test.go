package kustomize

import (
	"strings"
	"testing"
)

// tok returns the raw source text covered by r.
func tok(src string, r Ref) string { return src[r.Start:r.End] }

func mustParse(t *testing.T, src string) *File {
	t.Helper()
	f, err := Parse([]byte(src))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return f
}

func TestParseBlockSequence(t *testing.T) {
	src := "apiVersion: kustomize.config.k8s.io/v1beta1\n" +
		"kind: Kustomization\n" +
		"resources:\n" +
		"  - ../../base   # the base\n" +
		"  - deployment.yaml\n" +
		"  - 'single quoted.yaml'\n" +
		"  - \"double \\\"q\\\".yaml\"\n" +
		"  - 'it''s.yaml'\n"
	f := mustParse(t, src)
	want := []struct{ value, raw string }{
		{"../../base", "../../base"},
		{"deployment.yaml", "deployment.yaml"},
		{"single quoted.yaml", "'single quoted.yaml'"},
		{`double "q".yaml`, `"double \"q\".yaml"`},
		{"it's.yaml", "'it''s.yaml'"},
	}
	if len(f.Refs) != len(want) {
		t.Fatalf("got %d refs, want %d: %+v", len(f.Refs), len(want), f.Refs)
	}
	for i, w := range want {
		r := f.Refs[i]
		if r.Field != FieldResources || r.Value != w.value || tok(src, r) != w.raw {
			t.Errorf("ref %d = %+v raw %q; want value %q raw %q", i, r, tok(src, r), w.value, w.raw)
		}
	}
}

func TestParseMultilineQuotedPaths(t *testing.T) {
	for _, tc := range []struct{ raw, value string }{
		{"\"service\\\n    .yaml\"", "service.yaml"},
		{"\"service\\\r\n    \\\"prod\\\".yaml\"", `service"prod".yaml`},
		{"'it''s\n    here.yaml'", "it's here.yaml"},
	} {
		src := "resources: [" + tc.raw + ", next.yaml]\n"
		f := mustParse(t, src)
		if len(f.Refs) != 2 || f.Refs[0].Value != tc.value || tok(src, f.Refs[0]) != tc.raw || tok(src, f.Refs[1]) != "next.yaml" {
			t.Errorf("parsing %q: got %+v", src, f.Refs)
		}
	}
}

func TestParseFlowSequenceAndUnicode(t *testing.T) {
	src := "resources: [日本/base, '😀x', b]\n"
	f := mustParse(t, src)
	raws := []string{"日本/base", "'😀x'", "b"}
	if len(f.Refs) != 3 {
		t.Fatalf("got %+v", f.Refs)
	}
	for i, raw := range raws {
		if got := tok(src, f.Refs[i]); got != raw {
			t.Errorf("ref %d raw = %q, want %q", i, got, raw)
		}
	}
}

func TestParseUnicodeBeforeValueOnSameLine(t *testing.T) {
	// Non-ASCII flow items before the target exercise rune-based columns.
	src := "resources: ['é', \"ü\", café, 😀/dir]\n"
	f := mustParse(t, src)
	if got := tok(src, f.Refs[3]); got != "😀/dir" {
		t.Fatalf("raw = %q", got)
	}
}

func TestParseUTF8BOM(t *testing.T) {
	src := "\ufeffresources: [日本/base, '😀.yaml', a.yaml]\r\ncomponents: [../common]\r\n"
	f := mustParse(t, src)
	want := []string{"日本/base", "'😀.yaml'", "a.yaml", "../common"}
	if len(f.Refs) != len(want) {
		t.Fatalf("got %+v", f.Refs)
	}
	for i, raw := range want {
		r := f.Refs[i]
		if r.Start != strings.Index(src, raw) || tok(src, r) != raw {
			t.Errorf("ref %d = %+v, want token %q in original buffer", i, r, raw)
		}
	}
}

func TestParseCRLF(t *testing.T) {
	src := "resources:\r\n  - a.yaml\r\n  - 'b.yaml'\r\n"
	f := mustParse(t, src)
	if len(f.Refs) != 2 || tok(src, f.Refs[0]) != "a.yaml" || tok(src, f.Refs[1]) != "'b.yaml'" {
		t.Fatalf("got %+v", f.Refs)
	}
}

func TestParseRefsSortedBySource(t *testing.T) {
	f := mustParse(t, "patches:\n  - path: b.yaml\nresources:\n  - a.yaml\n")
	if len(f.Refs) != 2 || f.Refs[0].Value != "b.yaml" || f.Refs[1].Value != "a.yaml" {
		t.Fatalf("got %+v", f.Refs)
	}
}

func TestParsePatchPaths(t *testing.T) {
	src := "patches:\n" +
		"  - path: a.yaml\n" +
		"  - target:\n" +
		"      kind: Deployment\n" +
		"    path: 'b.yaml'\n" +
		"  - patch: |-\n" +
		"      - op: replace\n" +
		"        path: /spec/replicas\n" + // inside an inline patch: not a reference
		"  - {path: c.yaml, target: {kind: X}}\n" +
		"  - just-a-string\n" + // invalid in kustomize: ignored
		"patchesJson6902:\n" +
		"  - target: {kind: Deployment}\n" +
		"    path: d.yaml\n" +
		"patchesStrategicMerge:\n" +
		"  - e.yaml\n" +
		"  - |-\n" +
		"    kind: Deployment\n" +
		"  - \"kind: Deployment\\nmetadata: {}\"\n" // inline patch in a quoted string
	f := mustParse(t, src)
	want := []struct {
		field      Field
		value, raw string
	}{
		{FieldPatches, "a.yaml", "a.yaml"},
		{FieldPatches, "b.yaml", "'b.yaml'"},
		{FieldPatches, "c.yaml", "c.yaml"},
		{FieldPatchesJson6902, "d.yaml", "d.yaml"},
		{FieldPatchesStrategicMerge, "e.yaml", "e.yaml"},
	}
	if len(f.Refs) != len(want) {
		t.Fatalf("got %d refs, want %d: %+v", len(f.Refs), len(want), f.Refs)
	}
	for i, w := range want {
		r := f.Refs[i]
		if r.Field != w.field || r.Value != w.value || tok(src, r) != w.raw {
			t.Errorf("ref %d = %+v raw %q; want %s %q raw %q", i, r, tok(src, r), w.field, w.value, w.raw)
		}
	}
}

func TestFieldMustBeFile(t *testing.T) {
	for f, want := range map[Field]bool{
		FieldResources:             false,
		FieldBases:                 false,
		FieldComponents:            false,
		FieldGenerators:            false,
		FieldTransformers:          false,
		FieldValidators:            false,
		FieldCrds:                  true,
		FieldConfigurations:        true,
		FieldPatches:               true,
		FieldPatchesJson6902:       true,
		FieldPatchesStrategicMerge: true,
		FieldReplacements:          true,
		FieldConfigMapGenerator:    true,
		FieldSecretGenerator:       true,
		FieldHelmCharts:            true,
		FieldOpenAPI:               true,
	} {
		if f.MustBeFile() != want {
			t.Errorf("%s.MustBeFile() = %v", f, !want)
		}
		if f.IsKustomizationEdge() == want {
			t.Errorf("%s.IsKustomizationEdge() = %v", f, want)
		}
	}
}

func TestParseAllPathFields(t *testing.T) {
	src := `bases:
  - ../legacy
components:
  - ../components/monitoring
crds:
  - crds/thing.yaml
configurations:
  - kustomizeconfig.yaml
generators:
  - gen.yaml
  - |-
    apiVersion: builtin
    kind: ConfigMapGenerator
transformers: [labels.yaml]
validators:
  - validator.yaml
replacements:
  - path: replacement.yaml
  - source: {kind: X}
    targets: []
configMapGenerator:
  - name: cfg
    files:
      - app.properties
      - config.json=configs/prod.json
      - "quoted=q.txt"
      - empty=
    envs:
      - app.env
    literals:
      - KEY=value
secretGenerator:
  - name: sec
    env: secret.env
    files: [tls.crt]
helmCharts:
  - name: chart
    valuesFile: values.yaml
    additionalValuesFiles:
      - values-prod.yaml
openapi:
  path: schema.json
`
	f := mustParse(t, src)
	want := []struct {
		field      Field
		value, raw string
	}{
		{FieldBases, "../legacy", "../legacy"},
		{FieldComponents, "../components/monitoring", "../components/monitoring"},
		{FieldCrds, "crds/thing.yaml", "crds/thing.yaml"},
		{FieldConfigurations, "kustomizeconfig.yaml", "kustomizeconfig.yaml"},
		{FieldGenerators, "gen.yaml", "gen.yaml"},
		{FieldTransformers, "labels.yaml", "labels.yaml"},
		{FieldValidators, "validator.yaml", "validator.yaml"},
		{FieldReplacements, "replacement.yaml", "replacement.yaml"},
		{FieldConfigMapGenerator, "app.properties", "app.properties"},
		{FieldConfigMapGenerator, "configs/prod.json", "configs/prod.json"}, // only the path part of key=path
		{FieldConfigMapGenerator, "q.txt", "q.txt"},
		{FieldConfigMapGenerator, "app.env", "app.env"},
		{FieldSecretGenerator, "secret.env", "secret.env"},
		{FieldSecretGenerator, "tls.crt", "tls.crt"},
		{FieldHelmCharts, "values.yaml", "values.yaml"},
		{FieldHelmCharts, "values-prod.yaml", "values-prod.yaml"},
		{FieldOpenAPI, "schema.json", "schema.json"},
	}
	if len(f.Refs) != len(want) {
		for _, r := range f.Refs {
			t.Logf("%s %q", r.Field, r.Value)
		}
		t.Fatalf("got %d refs, want %d", len(f.Refs), len(want))
	}
	for i, w := range want {
		r := f.Refs[i]
		if r.Field != w.field || r.Value != w.value || tok(src, r) != w.raw {
			t.Errorf("ref %d = %s %q raw %q; want %s %q raw %q", i, r.Field, r.Value, tok(src, r), w.field, w.value, w.raw)
		}
	}
}

func TestParseIgnoresUnrelated(t *testing.T) {
	cases := map[string]string{
		"empty":            "",
		"comment only":     "# nothing\n",
		"scalar root":      "just a string\n",
		"list root":        "- a\n- b\n",
		"no resources":     "kind: Kustomization\nnamePrefix: x-\n",
		"resources null":   "resources:\n",
		"resources scalar": "resources: base\n",
		"resources map":    "resources:\n  a: b\n",
		"nested resources": "spec:\n  resources:\n    - a\n",
		"non-scalar items": "resources:\n  - {path: a}\n  - [b]\n  - ''\n",
		"block scalar":     "resources:\n  - |\n    a\n",
	}
	for name, src := range cases {
		t.Run(name, func(t *testing.T) {
			f := mustParse(t, src)
			if len(f.Refs) != 0 {
				t.Errorf("got refs %+v", f.Refs)
			}
		})
	}
}

func TestParseMultiDocumentUsesFirst(t *testing.T) {
	src := "resources:\n  - first\n---\nresources:\n  - second\n---\n: : bad yaml ]\n"
	f := mustParse(t, src)
	if len(f.Refs) != 1 || f.Refs[0].Value != "first" {
		t.Fatalf("got %+v", f.Refs)
	}
}

func TestParseMalformed(t *testing.T) {
	for _, src := range []string{
		"resources:\n  - a\n bad: [\n",
		"resources: [a, b\n",
		"\t- tab indented\n",
		"key: \"unterminated\n",
	} {
		if f, err := Parse([]byte(src)); err == nil {
			t.Errorf("Parse(%q) = %+v, want error", src, f)
		}
	}
}

func TestParseDuplicateKeyCollectsBoth(t *testing.T) {
	// yaml.v3 Node decoding does not reject duplicate keys. Navigation stays
	// useful for both; a diagnostic is planned for M5.
	f := mustParse(t, "resources:\n  - a\nresources:\n  - b\n")
	if len(f.Refs) != 2 {
		t.Fatalf("got %+v", f.Refs)
	}
	if len(f.DuplicateKeys) != 1 || f.DuplicateKeys[0].Value != "resources" || f.DuplicateKeys[0].Start != 17 {
		t.Fatalf("duplicate keys = %+v", f.DuplicateKeys)
	}
}

func TestParseAnchorsAndAliases(t *testing.T) {
	src := "x: &b base\nresources:\n  - *b\n  - &c other\n"
	f := mustParse(t, src)
	// Aliases are not scalars in the source position sense; skip them.
	// The anchored scalar's token starts at its anchor, which is not the
	// value text, so it is skipped too rather than given a wrong range.
	for _, r := range f.Refs {
		if tok(src, r) != r.Value {
			t.Errorf("range %q does not match value %q", tok(src, r), r.Value)
		}
	}
}

func TestRefAt(t *testing.T) {
	src := "resources:\n  - ../base\n  - \"x.yaml\"\n"
	f := mustParse(t, src)
	base := strings.Index(src, "../base")
	quoted := strings.Index(src, `"x.yaml"`)

	cases := []struct {
		off  int
		want string
		ok   bool
	}{
		{base, "../base", true},
		{base + 3, "../base", true},
		{base + len("../base"), "../base", true}, // just after the token
		{base - 1, "", false},                    // on the space before
		{quoted, "x.yaml", true},                 // on the opening quote
		{quoted + len(`"x.yaml"`), "x.yaml", true},
		{0, "", false}, // on the key
	}
	for _, c := range cases {
		r, ok := f.RefAt(c.off)
		if ok != c.ok || r.Value != c.want {
			t.Errorf("RefAt(%d) = %q,%v; want %q,%v", c.off, r.Value, ok, c.want, c.ok)
		}
	}
	var nilFile *File
	if _, ok := nilFile.RefAt(0); ok {
		t.Error("nil File should match nothing")
	}
}

func TestIsKustomizationFile(t *testing.T) {
	for path, want := range map[string]bool{
		"/a/kustomization.yaml": true,
		"/a/kustomization.yml":  true,
		"/a/Kustomization":      true,
		"/a/Kustomization.yaml": false,
		"/a/deployment.yaml":    false,
		"kustomization.yaml":    true,
	} {
		if got := IsKustomizationFile(path); got != want {
			t.Errorf("IsKustomizationFile(%q) = %v", path, got)
		}
	}
	if got := FileNames(); len(got) != 3 || got[0] != "kustomization.yaml" {
		t.Errorf("FileNames() = %v", got)
	}
}

func FuzzParse(f *testing.F) {
	f.Add("resources:\n  - a\n  - 'b'\n")
	f.Add("resources: [日本, \"😀\"]\r\n")
	f.Add("resources:\n- \"unterminated\n")
	f.Add("patches:\n  - path: a.yaml\n    target: {kind: X}\npatchesStrategicMerge: [b]\n")
	f.Fuzz(func(t *testing.T, src string) {
		file, err := Parse([]byte(src))
		if err != nil {
			return
		}
		for _, r := range file.Refs {
			if r.Start < 0 || r.End > len(src) || r.Start >= r.End {
				t.Fatalf("bad range %+v for %q", r, src)
			}
		}
	})
}

func TestParsePatchTargets(t *testing.T) {
	src := "patches:\n" +
		"  - path: a.yaml\n" +
		"    target:\n" +
		"      group: apps\n" +
		"      version: v1\n" +
		"      kind: Deployment\n" +
		"      name: web-.*\n" +
		"      namespace: prod\n" +
		"  - path: b.yaml\n" +
		"patchesJson6902:\n" +
		"  - target: {kind: Service, name: svc}\n" +
		"    path: c.yaml\n"
	f := mustParse(t, src)
	if len(f.Refs) != 3 {
		t.Fatalf("got %+v", f.Refs)
	}
	if got, want := *f.Refs[0].Target, (Selector{"apps", "v1", "Deployment", "web-.*", "prod"}); got != want {
		t.Errorf("target 0 = %+v", got)
	}
	if f.Refs[1].Target != nil {
		t.Errorf("target 1 = %+v, want nil", f.Refs[1].Target)
	}
	if got := f.Refs[2].Target; got == nil || got.Kind != "Service" || got.Name != "svc" {
		t.Errorf("target 2 = %+v", got)
	}
}
