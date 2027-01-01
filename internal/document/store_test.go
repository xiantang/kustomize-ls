package document

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestStoreOverlaysDisk(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "kustomization.yaml")
	if err := os.WriteFile(p, []byte("disk"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := NewStore()

	got, err := s.ReadFile(p)
	if err != nil || string(got) != "disk" {
		t.Fatalf("ReadFile before open = %q, %v", got, err)
	}

	s.Open(p, 1, []byte("buffer"))
	if got, _ := s.ReadFile(filepath.Join(dir, ".", "kustomization.yaml")); string(got) != "buffer" {
		t.Fatalf("ReadFile after open = %q (path should be cleaned)", got)
	}

	s.Close(p)
	if got, _ := s.ReadFile(p); string(got) != "disk" {
		t.Fatalf("ReadFile after close = %q", got)
	}
}

func TestStoreIgnoresStaleVersions(t *testing.T) {
	s := NewStore()
	s.Open("/x", 1, []byte("v1"))
	if !s.Update("/x", 3, []byte("v3")) {
		t.Fatal("newer update rejected")
	}
	if s.Update("/x", 2, []byte("v2")) {
		t.Fatal("stale update applied")
	}
	if d, _ := s.Get("/x"); string(d.Content) != "v3" || d.Version != 3 {
		t.Fatalf("got %q v%d", d.Content, d.Version)
	}
	// Equal versions are accepted (some clients reuse a version on resync).
	if !s.Update("/x", 3, []byte("v3b")) {
		t.Fatal("equal version rejected")
	}
}

func TestStoreCopiesInput(t *testing.T) {
	s := NewStore()
	buf := []byte("abc")
	s.Open("/x", 1, buf)
	buf[0] = 'X'
	if d, _ := s.Get("/x"); string(d.Content) != "abc" {
		t.Fatalf("store aliased caller buffer: %q", d.Content)
	}
}

func TestStoreKind(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "f.yaml")
	if err := os.WriteFile(f, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	s := NewStore()
	unsaved := filepath.Join(dir, "new.yaml")
	s.Open(unsaved, 1, nil)

	for path, want := range map[string]Kind{
		dir:                           KindDir,
		f:                             KindFile,
		unsaved:                       KindFile,
		os.DevNull:                    KindNone,
		filepath.Join(dir, "missing"): KindNone,
	} {
		if got := s.Kind(path); got != want {
			t.Errorf("Kind(%s) = %v, want %v", path, got, want)
		}
	}
}

func TestStoreConcurrent(t *testing.T) {
	s := NewStore()
	var wg sync.WaitGroup
	for i := range 50 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			s.Update("/x", int32(i), []byte{byte(i)})
		}()
		go func() {
			defer wg.Done()
			_, _ = s.ReadFile("/x")
			s.Kind("/x")
		}()
	}
	wg.Wait()
	if d, ok := s.Get("/x"); !ok || d.Version != 49 {
		t.Fatalf("final version = %d, want 49", d.Version)
	}
}
