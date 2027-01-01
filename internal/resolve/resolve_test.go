package resolve

import (
	"errors"
	"os"
	"path/filepath"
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

func TestResource(t *testing.T) {
	root := t.TempDir()
	overlay := filepath.Join(root, "overlays", "dev")
	write(t, filepath.Join(overlay, "kustomization.yaml"), "")
	write(t, filepath.Join(overlay, "patch.yaml"), "")
	write(t, filepath.Join(root, "base", "kustomization.yaml"), "")
	write(t, filepath.Join(root, "yml", "kustomization.yml"), "")
	write(t, filepath.Join(root, "bare", "Kustomization"), "")
	write(t, filepath.Join(root, "both", "kustomization.yml"), "")
	write(t, filepath.Join(root, "both", "kustomization.yaml"), "")
	write(t, filepath.Join(root, "empty", "deploy.yaml"), "")
	write(t, filepath.Join(root, "café", "日本", "kustomization.yaml"), "")
	write(t, filepath.Join(root, "outside.yaml"), "")

	store := document.NewStore()
	cases := []struct {
		value string
		want  string
		err   error
	}{
		{"patch.yaml", filepath.Join(overlay, "patch.yaml"), nil},
		{"./patch.yaml", filepath.Join(overlay, "patch.yaml"), nil},
		{"  patch.yaml  ", filepath.Join(overlay, "patch.yaml"), nil},
		{"../../base", filepath.Join(root, "base", "kustomization.yaml"), nil},
		{"../../base/", filepath.Join(root, "base", "kustomization.yaml"), nil},
		{"../../yml", filepath.Join(root, "yml", "kustomization.yml"), nil},
		{"../../bare", filepath.Join(root, "bare", "Kustomization"), nil},
		{"../../both", filepath.Join(root, "both", "kustomization.yaml"), nil}, // konfig precedence
		{"../../café/日本", filepath.Join(root, "café", "日本", "kustomization.yaml"), nil},
		{"../../outside.yaml", filepath.Join(root, "outside.yaml"), nil},
		{filepath.Join(root, "base"), filepath.Join(root, "base", "kustomization.yaml"), nil}, // absolute
		{"file://" + filepath.Join(root, "base"), filepath.Join(root, "base", "kustomization.yaml"), nil},
		{"../../empty", "", ErrNoKustomization},
		{"missing.yaml", "", ErrNotFound},
		{"../../nope", "", ErrNotFound},
		{"", "", ErrInvalid},
		{"https://github.com/org/repo//base?ref=v1", "", ErrRemote},
		{"git::https://example.com/repo.git", "", ErrRemote},
		{"ssh://git@github.com/org/repo", "", ErrRemote},
		{"oci://registry/x", "", ErrRemote},
		{"git@github.com:org/repo.git//base", "", ErrRemote},
		{"github.com/org/repo/base?ref=v1.0.0", "", ErrRemote},
		{"github.com/org/repo//base", "", ErrRemote},
	}
	for _, c := range cases {
		got, err := Resource(overlay, c.value, store)
		if !errors.Is(err, c.err) || got != c.want {
			t.Errorf("Resource(%q) = %q, %v; want %q, %v", c.value, got, err, c.want, c.err)
		}
	}
}

func TestInvalidDirectoryReferences(t *testing.T) {
	root := t.TempDir()
	for value, want := range map[string]error{
		"file:////ambiguous":       ErrInvalid,
		"git@example.invalid:repo": ErrRemote,
		"  ":                       ErrInvalid,
	} {
		if path, err := Dir(root, value, document.NewStore()); path != "" || !errors.Is(err, want) {
			t.Errorf("Dir(%q) = %q, %v; want no path and %v", value, path, err, want)
		}
	}
}

func TestResourceLocalWinsOverRemoteLookalike(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "github.com", "org", "kustomization.yaml"), "")
	got, err := Resource(root, "github.com/org", document.NewStore())
	if err != nil || got != filepath.Join(root, "github.com", "org", "kustomization.yaml") {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestResourceUnsavedBuffer(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "base"), 0o755); err != nil {
		t.Fatal(err)
	}
	store := document.NewStore()
	if _, err := Resource(root, "base", store); !errors.Is(err, ErrNoKustomization) {
		t.Fatalf("before open: %v", err)
	}
	// A new, never-saved kustomization buffer in the directory counts.
	k := filepath.Join(root, "base", "kustomization.yaml")
	store.Open(k, 1, []byte("resources: []\n"))
	if got, err := Resource(root, "base", store); err != nil || got != k {
		t.Fatalf("after open: %q, %v", got, err)
	}
}

func TestResourceSymlinks(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "real", "kustomization.yaml"), "")
	write(t, filepath.Join(root, "real", "cm.yaml"), "")
	if err := os.Symlink(filepath.Join(root, "real"), filepath.Join(root, "linkdir")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	if err := os.Symlink(filepath.Join(root, "real", "cm.yaml"), filepath.Join(root, "link.yaml")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "nowhere"), filepath.Join(root, "dangling")); err != nil {
		t.Fatal(err)
	}
	// A symlink loop must not hang.
	if err := os.Symlink(filepath.Join(root, "loop"), filepath.Join(root, "loop")); err != nil {
		t.Fatal(err)
	}

	store := document.NewStore()
	cases := []struct {
		value, want string
		err         error
	}{
		// The path the user wrote is preserved, not the symlink target.
		{"linkdir", filepath.Join(root, "linkdir", "kustomization.yaml"), nil},
		{"link.yaml", filepath.Join(root, "link.yaml"), nil},
		{"dangling", "", ErrNotFound},
		{"loop", "", ErrNotFound},
	}
	for _, c := range cases {
		got, err := Resource(root, c.value, store)
		if !errors.Is(err, c.err) || got != c.want {
			t.Errorf("Resource(%q) = %q, %v; want %q, %v", c.value, got, err, c.want, c.err)
		}
	}
}

func TestFile(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "patch.yaml"), "")
	write(t, filepath.Join(root, "dir", "kustomization.yaml"), "")
	write(t, filepath.Join(root, "..", filepath.Base(root)+"-sibling.yaml"), "")

	store := document.NewStore()
	unsaved := filepath.Join(root, "unsaved.yaml")
	store.Open(unsaved, 1, nil)

	cases := []struct {
		value, want string
		err         error
	}{
		{"patch.yaml", filepath.Join(root, "patch.yaml"), nil},
		{"./patch.yaml", filepath.Join(root, "patch.yaml"), nil},
		{"../" + filepath.Base(root) + "-sibling.yaml", filepath.Join(filepath.Dir(root), filepath.Base(root)+"-sibling.yaml"), nil},
		{"unsaved.yaml", unsaved, nil},
		{"file://" + filepath.Join(root, "patch.yaml"), filepath.Join(root, "patch.yaml"), nil},
		{"dir", "", ErrIsDir}, // a patch is never a directory
		{"missing.yaml", "", ErrNotFound},
		{"", "", ErrInvalid},
		{"https://example.com/patch.yaml", "", ErrRemote},
	}
	for _, c := range cases {
		got, err := File(root, c.value, store)
		if !errors.Is(err, c.err) || got != c.want {
			t.Errorf("File(%q) = %q, %v; want %q, %v", c.value, got, err, c.want, c.err)
		}
	}
}

func TestFluxSourcePaths(t *testing.T) {
	root := t.TempDir()
	for input, want := range map[string]string{"": root, "./": root, "/": root, "/apps": filepath.Join(root, "apps"), "../../apps": filepath.Join(root, "apps")} {
		got, err := FluxPath(root, input)
		if err != nil || got != want {
			t.Errorf("FluxPath(%q) = %q, %v; want %q", input, got, err, want)
		}
	}
}
