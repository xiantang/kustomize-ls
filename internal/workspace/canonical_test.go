package workspace

import (
	"io/fs"
	"path/filepath"
	"testing"
)

// On Windows even a path's root can be missing (an unmapped drive), so the
// search for an existing prefix must stop there and keep the path as is.
func TestCanonicalUnresolvableRoot(t *testing.T) {
	p := filepath.Join(t.TempDir(), "base", "app.yaml")
	var last string
	got := canonical(p, func(prefix string) (string, error) {
		last = prefix
		return "", fs.ErrNotExist
	})
	if got != p {
		t.Errorf("canonical(%q) = %q", p, got)
	}
	if filepath.Dir(last) != last {
		t.Errorf("stopped at %q before reaching the root", last)
	}
}
