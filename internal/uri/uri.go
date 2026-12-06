// Package uri converts between LSP document URIs and filesystem paths.
//
// It is a thin wrapper over go.lsp.dev/uri so the rest of the server deals
// only in cleaned, absolute filesystem paths.
package uri

import (
	"fmt"
	"path/filepath"

	lspuri "go.lsp.dev/uri"
)

// ToPath returns the cleaned filesystem path for a file:// URI.
func ToPath(s string) (string, error) {
	u, err := lspuri.ParseStrict(s)
	if err != nil {
		return "", fmt.Errorf("parse uri %q: %w", s, err)
	}
	if !u.IsFile() {
		return "", fmt.Errorf("unsupported uri scheme %q in %q", u.Scheme(), s)
	}
	p := u.FsPath()
	if p == "" {
		return "", fmt.Errorf("empty path in uri %q", s)
	}
	return filepath.Clean(p), nil
}

// FromPath returns the canonical file:// URI for a filesystem path.
func FromPath(path string) string {
	return string(lspuri.File(filepath.Clean(path)))
}
