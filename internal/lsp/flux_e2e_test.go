package lsp

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"go.lsp.dev/protocol"
)

// fluxRepo copies a fixture into a temporary Git work tree (a `.git` file
// marks the source root) and returns its path.
func fluxRepo(t *testing.T, name string) string {
	t.Helper()
	root := t.TempDir()
	if err := os.CopyFS(root, os.DirFS(fixture(t, name))); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".git"), []byte("gitdir: elsewhere"), 0644); err != nil {
		t.Fatal(err)
	}
	return root
}

// editsOf flattens a workspace edit to "file: newText" and
// "rename old -> new" lines, relative to root.
func editsOf(t *testing.T, root string, edit *protocol.WorkspaceEdit) []string {
	t.Helper()
	if edit == nil {
		return nil
	}
	data, err := json.Marshal(edit.DocumentChanges)
	if err != nil {
		t.Fatal(err)
	}
	var changes []struct {
		Kind         string `json:"kind"`
		OldURI       string `json:"oldUri"`
		NewURI       string `json:"newUri"`
		TextDocument struct {
			URI string `json:"uri"`
		} `json:"textDocument"`
		Edits []struct {
			NewText string `json:"newText"`
		} `json:"edits"`
	}
	if err := json.Unmarshal(data, &changes); err != nil {
		t.Fatal(err)
	}
	rel := func(u string) string {
		r, _ := filepath.Rel(root, strings.TrimPrefix(u, "file://"))
		return filepath.ToSlash(r)
	}
	var out []string
	for _, c := range changes {
		if c.Kind == "rename" {
			out = append(out, "rename "+rel(c.OldURI)+" -> "+rel(c.NewURI))
			continue
		}
		for _, e := range c.Edits {
			out = append(out, rel(c.TextDocument.URI)+": "+e.NewText)
		}
	}
	slices.Sort(out)
	return out
}

func (h *harness) rename(path string, line, char uint32, newName string) (*protocol.WorkspaceEdit, error) {
	h.t.Helper()
	return h.server.Rename(h.ctx, &protocol.RenameParams{
		TextDocumentPositionParams: protocol.TextDocumentPositionParams{
			TextDocument: protocol.TextDocumentIdentifier{URI: fileURI(path)},
			Position:     protocol.Position{Line: line, Character: char},
		},
		NewName: newName,
	})
}

func (h *harness) willRename(from, to string) *protocol.WorkspaceEdit {
	h.t.Helper()
	edit, err := h.server.WillRenameFiles(h.ctx, &protocol.RenameFilesParams{Files: []protocol.FileRename{
		{OldURI: string(fileURI(from)), NewURI: string(fileURI(to))},
	}})
	if err != nil {
		h.t.Fatal(err)
	}
	return edit
}

// settledDiagnostics opens path and returns its diagnostics once published.
func (h *harness) settledDiagnostics(path string) []protocol.Diagnostic {
	h.t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		h.t.Fatal(err)
	}
	h.open(path, 1, string(content))
	h.waitDiagnostics(path, func([]protocol.Diagnostic) bool { return true })
	time.Sleep(100 * time.Millisecond) // let a pending re-publish land
	h.client.mu.Lock()
	defer h.client.mu.Unlock()
	return h.client.diags[path]
}

// TestFluxDocsExamples drives the server through the examples of the Flux
// Kustomization API docs (fluxcd.io/flux/components/kustomize/kustomizations),
// collected into one multi-document file of a monorepo.
func TestFluxDocsExamples(t *testing.T) {
	root := fluxRepo(t, "flux-docs")
	flux := filepath.Join(root, "clusters/prod/flux.yaml")
	// The decryption example deploys the source root. It is added here, not
	// in the fixture, where "./" would be the kustomize-ls repo itself.
	f, err := os.OpenFile(flux, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`---
apiVersion: kustomize.toolkit.fluxcd.io/v1
kind: Kustomization
metadata:
  name: sops-encrypted
  namespace: default
spec:
  interval: 5m
  path: "./"
  sourceRef:
    kind: GitRepository
    name: repository-with-secrets
  decryption:
    provider: sops
    secretRef:
      name: sops-keys-and-credentials
`); err != nil {
		t.Fatal(err)
	}
	f.Close()
	h := newHarness(t, root)

	for token, want := range map[string]string{
		`"./kustomize"`:               "kustomize/kustomization.yaml",
		`"./deploy"`:                  "deploy/kustomization.yaml",
		`"./releases/"`:               "releases", // Flux generates the kustomization
		`./path/to/sealed/secrets`:    "path/to/sealed/secrets",
		`"./cert-manager/controller"`: "cert-manager/controller/kustomization.yaml",
		`"./cert-manager/certs"`:      "cert-manager/certs/kustomization.yaml",
		`"./apps/podinfo"`:            "apps/podinfo/kustomization.yaml",
		`../ingress`:                  "apps/ingress/kustomization.yaml",
		`../tls`:                      "apps/tls/kustomization.yaml",
		`"./"`:                        "kustomization.yaml",
	} {
		l, c := pos(t, flux, token)
		if got := h.definition(flux, l, c+2); got != filepath.Join(root, want) {
			t.Errorf("definition %s = %q, want %s", token, got, want)
		}
	}
	// Paths that are not Flux source paths: patch ops, images, postBuild
	// sources, dependsOn names, the GitRepository URL.
	for _, token := range []string{"/spec/template/spec/securityContext", "my-registry/podinfo", "cluster-vars", "- name: cert-manager", "https://github.com"} {
		l, c := pos(t, flux, token)
		if got := h.definition(flux, l, c+2); got != "" {
			t.Errorf("definition on %q = %s, want none", token, got)
		}
	}

	l, c := pos(t, flux, `"./releases/"`)
	if hover := h.hover(flux, l, c+2); !strings.Contains(hover, "Flux generates a kustomization") {
		t.Errorf("hover ./releases/ = %q", hover)
	}
	for target, want := range map[string]string{
		"kustomize/kustomization.yaml":          `clusters/prod/flux.yaml:`,
		"releases/hr.yaml":                      `clusters/prod/flux.yaml:`,
		"apps/ingress/kustomization.yaml":       `clusters/prod/flux.yaml:`,
		"cert-manager/certs/kustomization.yaml": `clusters/prod/flux.yaml:`,
	} {
		refs := h.references(root, filepath.Join(root, target), 0, 0)
		if len(refs) != 1 || !strings.HasPrefix(refs[0], want) {
			t.Errorf("references %s = %v", target, refs)
		}
	}

	ds := h.settledDiagnostics(flux)
	if len(ds) != 1 || !strings.Contains(fmt.Sprint(ds[0].Message), "./missing/dir") || ds[0].Severity != protocol.DiagnosticSeverityWarning {
		t.Errorf("diagnostics = %+v, want one warning on ./missing/dir", ds)
	}

	l, c = pos(t, flux, `"./"`)
	if _, err := h.rename(flux, l, c+2, "x"); err == nil || !strings.Contains(err.Error(), "source root") {
		t.Errorf("renaming the source root: err = %v", err)
	}
	l, c = pos(t, flux, `../tls`)
	edit, err := h.rename(flux, l, c+2, "../security/tls")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := editsOf(t, root, edit), []string{"clusters/prod/flux.yaml: ../security/tls", "rename apps/tls -> apps/security/tls"}; !slices.Equal(got, want) {
		t.Errorf("rename component = %v, want %v", got, want)
	}
	got := editsOf(t, root, h.willRename(filepath.Join(root, "cert-manager"), filepath.Join(root, "infra/cert-manager")))
	if want := []string{`clusters/prod/flux.yaml: "./infra/cert-manager/certs"`, `clusters/prod/flux.yaml: "./infra/cert-manager/controller"`}; !slices.Equal(got, want) {
		t.Errorf("move cert-manager = %v, want %v", got, want)
	}
}

// TestFluxArtifactGenerator uses the layout of
// github.com/fluxcd/flux2-kustomize-helm-example (Flux 2.7+): Kustomizations
// take an ExternalArtifact source assembled by an ArtifactGenerator, whose
// copy rules map artifact paths (./staging, ./controllers) to repo
// directories (apps/staging, infrastructure/controllers). Both clusters
// declare a generator with the same name and namespace.
func TestFluxArtifactGenerator(t *testing.T) {
	root := fluxRepo(t, "flux-artifacts")
	h := newHarness(t, root)
	at := func(file, token string) (string, uint32, uint32) {
		p := filepath.Join(root, file)
		l, c := pos(t, p, token)
		return p, l, c + 3
	}

	for _, tc := range []struct{ file, token, want string }{
		{"clusters/staging/apps.yaml", "./staging", "apps/staging/kustomization.yaml"},
		{"clusters/production/apps.yaml", "./production", "apps/production/kustomization.yaml"},
		{"clusters/staging/infrastructure.yaml", "./controllers", "infrastructure/controllers/kustomization.yaml"},
		{"clusters/production/infrastructure.yaml", "./configs", "infrastructure/configs/kustomization.yaml"},
	} {
		p, l, c := at(tc.file, tc.token)
		if got := h.definition(p, l, c); got != filepath.Join(root, tc.want) {
			t.Errorf("%s %s: definition = %q, want %s", tc.file, tc.token, got, tc.want)
		}
		if ds := h.settledDiagnostics(p); len(ds) != 0 {
			t.Errorf("%s: diagnostics %+v", tc.file, ds)
		}
	}
	if refs := h.references(root, filepath.Join(root, "apps/staging/kustomization.yaml"), 0, 0); len(refs) != 1 || !strings.HasPrefix(refs[0], "clusters/staging/apps.yaml:") {
		t.Errorf("references apps/staging = %v", refs)
	}
	if refs := h.references(root, filepath.Join(root, "infrastructure/controllers/kustomization.yaml"), 0, 0); len(refs) != 2 {
		t.Errorf("references infrastructure/controllers = %v", refs)
	}

	p, l, c := at("clusters/staging/infrastructure.yaml", "./controllers")
	edit, err := h.rename(p, l, c, "./ctrl")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"clusters/production/infrastructure.yaml: ./ctrl", "clusters/staging/infrastructure.yaml: ./ctrl", "rename infrastructure/controllers -> infrastructure/ctrl"}
	if got := editsOf(t, root, edit); !slices.Equal(got, want) {
		t.Errorf("rename ./controllers = %v, want %v", got, want)
	}
	p, l, c = at("clusters/staging/apps.yaml", "./staging")
	if _, err := h.rename(p, l, c, "./stage"); err == nil || !strings.Contains(err.Error(), "copy rules") {
		t.Errorf("rename outside the copy rules: err = %v", err)
	}
	got := editsOf(t, root, h.willRename(filepath.Join(root, "infrastructure/configs"), filepath.Join(root, "infrastructure/cfg")))
	if want := []string{"clusters/production/infrastructure.yaml: ./cfg", "clusters/staging/infrastructure.yaml: ./cfg"}; !slices.Equal(got, want) {
		t.Errorf("move infrastructure/configs = %v, want %v", got, want)
	}
	// apps/stage is outside every copy rule: the Flux entry can't follow.
	if got := editsOf(t, root, h.willRename(filepath.Join(root, "apps/staging"), filepath.Join(root, "apps/stage"))); len(got) != 0 {
		t.Errorf("move apps/staging = %v, want no edits", got)
	}
}

// TestFluxUnmappedSources: paths of sources that may live elsewhere are not
// reported as missing.
func TestFluxUnmappedSources(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, ".git"), []byte("gitdir: elsewhere"), 0644); err != nil {
		t.Fatal(err)
	}
	flux := filepath.Join(root, "flux.yaml")
	src := ""
	for _, kind := range []string{"ExternalArtifact", "OCIRepository", "Bucket"} {
		src += "---\napiVersion: kustomize.toolkit.fluxcd.io/v1\nkind: Kustomization\nmetadata:\n  name: x\nspec:\n  sourceRef:\n    kind: " + kind + "\n    name: x\n  path: ./" + strings.ToLower(kind) + "\n"
	}
	if err := os.WriteFile(flux, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, root)
	if ds := h.settledDiagnostics(flux); len(ds) != 0 {
		t.Errorf("diagnostics %+v, want none", ds)
	}
	l, c := pos(t, flux, "./externalartifact")
	if hover := h.hover(flux, l, c+2); !strings.Contains(hover, "not mapped to this repository") {
		t.Errorf("hover = %q", hover)
	}
	for _, kind := range []string{"OCIRepository", "Bucket"} {
		l, c := pos(t, flux, "./"+strings.ToLower(kind))
		if hover := h.hover(flux, l, c+2); !strings.Contains(hover, kind+" `x` may come from elsewhere") {
			t.Errorf("%s hover = %q", kind, hover)
		}
	}
}
