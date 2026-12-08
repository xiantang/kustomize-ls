// Package resolve maps a reference written in a kustomization to a local
// filesystem target. It performs no network access and never executes
// anything.
package resolve

import (
	"errors"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/xiantang/kustomize-ls/internal/document"
	"github.com/xiantang/kustomize-ls/internal/kustomize"
	"github.com/xiantang/kustomize-ls/internal/uri"
)

// FS reports what exists at a path. document.Store implements it so that
// open, unsaved buffers count as existing files.
type FS interface {
	Kind(path string) document.Kind
}

var (
	// ErrRemote means the reference points at a remote location (git, https, ...).
	ErrRemote = errors.New("remote reference")
	// ErrNotFound means nothing exists at the referenced local path.
	ErrNotFound = errors.New("referenced path not found")
	// ErrNoKustomization means the reference is a directory without a
	// kustomization file.
	ErrNoKustomization = errors.New("directory has no kustomization file")
	// ErrInvalid means the reference cannot be interpreted as a path.
	ErrInvalid = errors.New("invalid reference")
	// ErrIsDir means a reference that must name a file names a directory.
	ErrIsDir = errors.New("reference is a directory, not a file")
)

// Resource resolves an entry of `resources` (or any field with the same
// semantics) relative to kustomizationDir.
//
// A regular file resolves to itself. A directory resolves to its
// kustomization file, chosen in Kustomize's precedence order. The returned
// path is lexically cleaned but not symlink-evaluated, so the editor opens the
// path the user wrote. References outside the workspace (`../..`) are allowed
// because navigation is read-only.
func Resource(kustomizationDir, value string, fs FS) (string, error) {
	p, err := localPath(kustomizationDir, value)
	if err != nil {
		return "", err
	}

	switch fs.Kind(p) {
	case document.KindFile:
		return p, nil
	case document.KindDir:
		for _, name := range kustomize.FileNames() {
			candidate := filepath.Join(p, name)
			if fs.Kind(candidate) == document.KindFile {
				return candidate, nil
			}
		}
		return "", ErrNoKustomization
	}
	return "", notFound(value)
}

// KustomizationFilesIn returns every recognized kustomization file in dir, in
// Kustomize's precedence order. More than one is an error for Kustomize.
func KustomizationFilesIn(dir string, fs FS) []string {
	var out []string
	for _, name := range kustomize.FileNames() {
		if p := filepath.Join(dir, name); fs.Kind(p) == document.KindFile {
			out = append(out, p)
		}
	}
	return out
}

// File resolves a reference that must name a local file, such as a patch
// path (`patches[].path`, `patchesJson6902[].path`, `patchesStrategicMerge`).
// Kustomize loads these relative to the kustomization directory and never
// from a remote location.
func File(kustomizationDir, value string, fs FS) (string, error) {
	p, err := localPath(kustomizationDir, value)
	if err != nil {
		return "", err
	}
	switch fs.Kind(p) {
	case document.KindFile:
		return p, nil
	case document.KindDir:
		return "", ErrIsDir
	}
	return "", notFound(value)
}

// Dir resolves a reference that must name a local directory, such as
// helmGlobals.chartHome.
func Dir(kustomizationDir, value string, fs FS) (string, error) {
	p, err := localPath(kustomizationDir, value)
	if err != nil {
		return "", err
	}
	switch fs.Kind(p) {
	case document.KindDir:
		return p, nil
	case document.KindFile:
		return "", ErrNotADir
	}
	return "", ErrNotFound
}

// LocalPath returns the cleaned absolute path a local reference names,
// without checking that it exists. Remote references return ErrRemote.
func LocalPath(kustomizationDir, value string) (string, error) {
	return localPath(kustomizationDir, value)
}

// localPath turns a reference into a cleaned absolute path, converting
// file:// URIs and rejecting remote references.
func localPath(kustomizationDir, value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", ErrInvalid
	}
	if strings.HasPrefix(value, "file://") {
		p, err := uri.ToPath(value)
		if err != nil {
			return "", ErrInvalid
		}
		value = p
	} else if hasScheme(value) || strings.HasPrefix(value, "git@") {
		return "", ErrRemote
	}
	if !filepath.IsAbs(value) {
		value = filepath.Join(kustomizationDir, value)
	}
	return filepath.Clean(value), nil
}

// notFound classifies a failed local lookup. Kustomize tries a local path
// first and only then a remote one, so a hostless remote form such as
// "github.com/org/repo" is classified as remote only after the local lookup
// failed.
func notFound(value string) error {
	if looksRemote(strings.TrimSpace(value)) {
		return ErrRemote
	}
	return ErrNotFound
}

var schemeRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.\-]*(::[A-Za-z][A-Za-z0-9+.\-]*)?://`)

// hasScheme matches "https://", "ssh://", "oci://" and go-getter style
// "git::https://".
func hasScheme(s string) bool { return schemeRE.MatchString(s) }

// looksRemote matches Kustomize's hostless remote forms such as
// "github.com/org/repo//path?ref=v1".
func looksRemote(s string) bool {
	if strings.Contains(s, "?ref=") || strings.Contains(s, "?version=") || strings.Contains(s, "?timeout=") {
		return true
	}
	first, _, found := strings.Cut(s, "/")
	if !found || strings.HasPrefix(s, ".") {
		return false
	}
	// A host-like first segment: has a dot and no file extension we expect.
	return strings.Contains(first, ".") && !strings.HasSuffix(first, ".yaml") && !strings.HasSuffix(first, ".yml")
}

var ErrNoSourceRoot = errors.New("no enclosing Git source root")
var ErrNotADir = errors.New("reference must name a directory")

// ErrExternalSource means a Flux path belongs to a source that can't be
// mapped to the local repository (e.g. an ExternalArtifact without a local
// ArtifactGenerator copy rule covering it).
var ErrExternalSource = errors.New("source is not mapped to this repository")

func FluxPath(root, value string) (string, error) {
	if hasScheme(value) || strings.HasPrefix(value, "git@") {
		return "", ErrRemote
	}
	return filepath.Join(root, filepath.Clean("/"+value)), nil
}
