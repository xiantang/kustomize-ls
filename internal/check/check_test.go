package check

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xiantang/kustomize-ls/internal/document"
)

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

type want struct {
	code, token, msgPart string
}

func run(t *testing.T, path, content string, store *document.Store, wants []want) {
	t.Helper()
	got := Kustomization(path, []byte(content), store, nil)
	if len(got) != len(wants) {
		for _, d := range got {
			t.Logf("got %s %q: %s", d.Code, content[d.Start:d.End], d.Message)
		}
		t.Fatalf("got %d diagnostics, want %d", len(got), len(wants))
	}
	for i, w := range wants {
		d := got[i]
		if d.Code != w.code || content[d.Start:d.End] != w.token || !strings.Contains(d.Message, w.msgPart) || d.Severity != Error {
			t.Errorf("diag %d = %s %q %q (sev %d); want %s %q containing %q", i, d.Code, content[d.Start:d.End], d.Message, d.Severity, w.code, w.token, w.msgPart)
		}
	}
}

func TestCheckClean(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "base", "kustomization.yaml"), "resources: [d.yaml]\n")
	write(t, filepath.Join(root, "base", "d.yaml"), "")
	k := filepath.Join(root, "overlay", "kustomization.yaml")
	src := "resources:\n  - ../base\n  - https://github.com/org/repo//x?ref=v1\n"
	run(t, k, src, document.NewStore(), nil)
}

func TestCheckProblems(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "empty", "x.yaml"), "")
	write(t, filepath.Join(root, "both", "kustomization.yaml"), "")
	write(t, filepath.Join(root, "both", "kustomization.yml"), "")
	write(t, filepath.Join(root, "patchdir", "p.yaml"), "")
	k := filepath.Join(root, "kustomization.yaml")
	src := "resources:\n" +
		"  - missing.yaml\n" +
		"  - empty\n" +
		"  - both\n" +
		"patches:\n" +
		"  - path: patchdir\n" +
		"configMapGenerator:\n" +
		"  - name: c\n" +
		"    files: [k=absent.txt]\n" +
		"resources: []\n"
	run(t, k, src, document.NewStore(), []want{
		{CodeNotFound, "missing.yaml", `"missing.yaml" not found`},
		{CodeNoKustomization, "empty", "has no kustomization file"},
		{CodeAmbiguous, "both", "kustomization.yaml, kustomization.yml"},
		{CodeNotAFile, "patchdir", "is a directory"},
		{CodeNotFound, "absent.txt", "configMapGenerator"},
		{CodeDuplicateKey, "resources", `duplicate key "resources"`}, // the second one
	})
}

func TestCheckSyntax(t *testing.T) {
	src := "resources:\n  - a\n bad: [\n"
	got := Kustomization("/x/kustomization.yaml", []byte(src), document.NewStore(), nil)
	if len(got) != 1 || got[0].Code != CodeSyntax || !strings.HasPrefix(got[0].Message, "invalid YAML: ") {
		t.Fatalf("got %+v", got)
	}
	if strings.Contains(got[0].Message, "yaml: line") {
		t.Errorf("line prefix not stripped: %q", got[0].Message)
	}
	if line := strings.Count(src[:got[0].Start], "\n") + 1; line < 2 {
		t.Errorf("diagnostic on line %d, want the reported line", line)
	}
}

func TestFluxMalformedSecondDocument(t *testing.T) {
	src := []byte("kind: Service\n---\nspec: [\n")
	got := Flux(filepath.Join(t.TempDir(), "flux.yaml"), src, document.NewStore())
	if len(got) != 1 || got[0].Code != CodeSyntax || got[0].Severity != Error || got[0].Start < len("kind: Service\n---\n") || got[0].End > len(src) {
		t.Fatalf("expected a syntax error in the second document, got %+v", got)
	}
}

func TestLineRange(t *testing.T) {
	c := []byte("ab\r\ncd\nef")
	for line, want := range map[int]string{1: "ab", 2: "cd", 3: "ef", 9: ""} {
		s, e := lineRange(c, line)
		if got := string(c[s:e]); got != want {
			t.Errorf("line %d = %q, want %q", line, got, want)
		}
	}
}

func TestDescribeChainAbsoluteTargetFromRelativeBase(t *testing.T) {
	base := "overlay"
	target := filepath.Join(t.TempDir(), "base")
	chain := []string{
		filepath.Join(base, "kustomization.yaml"),
		filepath.Join(target, "Kustomization"),
		filepath.Join(base, "kustomization.yaml"),
	}
	if got, want := describeChain(base, chain), ". → "+filepath.ToSlash(target)+" → ."; got != want {
		t.Fatalf("describeChain = %q, want %q", got, want)
	}
}

func TestCheckCycle(t *testing.T) {
	root := t.TempDir()
	a := filepath.Join(root, "a", "kustomization.yaml")
	write(t, a, "resources: [../b]\n")
	write(t, filepath.Join(root, "b", "kustomization.yaml"), "components: [../c]\n")
	write(t, filepath.Join(root, "c", "kustomization.yaml"), "resources: [../a, ../d]\n")
	write(t, filepath.Join(root, "d", "kustomization.yaml"), "resources: [../d]\n") // self-loop elsewhere

	src := "resources: [../b]\n"
	run(t, a, src, document.NewStore(), []want{
		{CodeCycle, "../b", ". → ../b → ../c → ."},
	})

	// A self-reference.
	d := filepath.Join(root, "d", "kustomization.yaml")
	run(t, d, "resources: [../d]\n", document.NewStore(), []want{{CodeCycle, "../d", "circular reference: . → ."}})

	// No cycle: d's own loop is not reported on a.
	write(t, a, "resources: [../d]\n")
	run(t, a, "resources: [../d]\n", document.NewStore(), nil)
}

func TestCheckUsesUnsavedBuffers(t *testing.T) {
	root := t.TempDir()
	k := filepath.Join(root, "kustomization.yaml")
	store := document.NewStore()
	run(t, k, "resources: [new.yaml]\n", store, []want{{CodeNotFound, "new.yaml", "not found"}})
	store.Open(filepath.Join(root, "new.yaml"), 1, nil) // created in the editor, not saved
	run(t, k, "resources: [new.yaml]\n", store, nil)
}

func TestCheckHelmGlobals(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "charts", "x", "Chart.yaml"), "")
	write(t, filepath.Join(root, "file.yaml"), "")
	k := filepath.Join(root, "kustomization.yaml")
	// A missing directory is fine: kustomize creates it when pulling charts.
	run(t, k, "helmGlobals:\n  chartHome: charts\n  configHome: not-yet\n", document.NewStore(), nil)
	run(t, k, "helmGlobals:\n  chartHome: file.yaml\n", document.NewStore(), []want{{CodeNotAFile, "file.yaml", "needs a directory"}})
}
