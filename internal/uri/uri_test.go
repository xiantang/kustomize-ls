package uri

import (
	"path/filepath"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	for _, p := range []string{
		"/tmp/a/kustomization.yaml",
		"/tmp/café/kustomization.yaml",
		"/tmp/with space/日本/Kustomization",
		"/tmp/emoji😀/x.yaml",
	} {
		u := FromPath(p)
		got, err := ToPath(u)
		if err != nil {
			t.Fatalf("ToPath(%q): %v", u, err)
		}
		if got != p {
			t.Errorf("round trip %q -> %q -> %q", p, u, got)
		}
	}
}

func TestToPathDecodesPercentEncoding(t *testing.T) {
	got, err := ToPath("file:///tmp/caf%C3%A9/a%20b.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if want := "/tmp/café/a b.yaml"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestToPathImplicitRoot(t *testing.T) {
	// The URI parser resolves an omitted file path to the root.
	for _, s := range []string{"file:", "file://", "file:?query", "file:#fragment"} {
		if got, err := ToPath(s); err != nil || got != filepath.FromSlash("/") {
			t.Errorf("ToPath(%q) = %q, %v; want root", s, got, err)
		}
	}
}

func TestToPathCleans(t *testing.T) {
	got, err := ToPath("file:///tmp/a/../b/./c.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if want := "/tmp/b/c.yaml"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestToPathRejectsNonFile(t *testing.T) {
	for _, s := range []string{"untitled:Untitled-1", "https://example.com/k.yaml", "::bad"} {
		if _, err := ToPath(s); err == nil {
			t.Errorf("ToPath(%q): expected error", s)
		}
	}
}
