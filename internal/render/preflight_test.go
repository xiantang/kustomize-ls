package render

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"sigs.k8s.io/kustomize/kyaml/filesys"

	"github.com/xiantang/kustomize-ls/internal/document"
)

func TestRenderYAMLDiscardsCanceledOutput(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	out, err := renderYAML(ctx, func() ([]byte, error) {
		cancel()
		return []byte("apiVersion: v1\nkind: ConfigMap\nmetadata: {name: app}\n"), nil
	})
	if out != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("expected canceled render without output, got %q, %v", out, err)
	}
}

type cancelOnResource struct {
	*document.Store
	cancel context.CancelFunc
	first  string
}

func (s *cancelOnResource) Kind(path string) document.Kind {
	kind := s.Store.Kind(path)
	if path == s.first && kind == document.KindFile {
		s.cancel()
	}
	return kind
}

func TestPreflightCancellationBetweenReferences(t *testing.T) {
	root := t.TempDir()
	k := filepath.Join(root, "kustomization.yaml")
	first := filepath.Join(root, "one.yaml")
	write(t, k, "resources: [one.yaml, missing.yaml]\n")
	write(t, first, "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: one}\n")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	fs := &cancelOnResource{Store: document.NewStore(), cancel: cancel, first: first}
	if err := preflight(ctx, k, fs); !errors.Is(err, context.Canceled) {
		t.Fatalf("want cancellation before resolving missing.yaml, got %v", err)
	}
}

func TestPreflightSharedBase(t *testing.T) {
	root := t.TempDir()
	k := filepath.Join(root, "kustomization.yaml")
	write(t, k, "resources: [a, b]\n")
	for _, name := range []string{"a", "b"} {
		write(t, filepath.Join(root, name, "kustomization.yaml"), "resources: [../base]\n")
	}
	write(t, filepath.Join(root, "base", "kustomization.yaml"), "resources: []\n")
	store := document.NewStore()
	// A redundant fifth read would cancel the traversal.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	fs := &cancelOnRead{Store: store, at: 5, cancel: cancel}
	if err := preflight(ctx, k, fs); err != nil || fs.reads != 4 {
		t.Fatalf("want one read per distinct kustomization, got %d reads, err=%v", fs.reads, err)
	}
	missing := filepath.Join(root, "gone.yaml")
	if err := preflight(t.Context(), missing, store); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing input: got %v", err)
	}
	cancel()
	if err := preflight(ctx, missing, store); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation before disk read, got %v", err)
	}
}

func TestOverlayExists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "unsaved.yaml")
	store := document.NewStore()
	fs := overlayFS{FileSystem: filesys.MakeFsOnDisk(), buffers: store, ctx: t.Context()}
	if fs.Exists(path) {
		t.Fatal("absent file reported present")
	}
	store.Open(path, 1, []byte("kind: Service\n"))
	if !fs.Exists(path) {
		t.Fatal("unsaved file missing from overlay")
	}
	store.Close(path)
	if fs.Exists(path) {
		t.Fatal("closed unsaved file still visible")
	}
	write(t, path, "kind: Service\n")
	if !fs.Exists(path) {
		t.Fatal("disk file missing from overlay")
	}
}
