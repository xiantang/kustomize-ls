// Package workspace finds kustomization files under workspace roots and
// answers "who references this file?" questions across them.
//
// There is no persistent index yet: each query scans the roots. Directory
// symlinks are not followed while scanning, so symlink loops cannot hang it.
package workspace

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/xiantang/kustomize-ls/internal/document"
	"github.com/xiantang/kustomize-ls/internal/kustomize"
	"github.com/xiantang/kustomize-ls/internal/resolve"
)

// FS is the file access workspace needs. document.Store implements it so
// open, unsaved buffers take priority over disk.
type FS interface {
	resolve.FS
	ReadFile(path string) ([]byte, error)
	Paths() []string
}

// maxEntries bounds one scan so a huge tree cannot stall the server.
const maxEntries = 200_000

// skipDirs are directory names never scanned.
var skipDirs = map[string]bool{
	"node_modules": true,
	"vendor":       true,
	".terraform":   true,
}

// KustomizationFiles returns every kustomization file under roots plus every
// open buffer that is a kustomization file (which may not exist on disk yet),
// sorted and deduplicated. Hidden directories (".git", ".cache", ...) and
// skipDirs are not scanned.
func KustomizationFiles(roots []string, fsys FS) []string {
	seen := make(map[string]bool)
	var out []string
	add := func(p string) {
		p = filepath.Clean(p)
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}

	entries := 0
	for _, root := range roots {
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				if d != nil && d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			entries++
			if entries > maxEntries {
				return fs.SkipAll
			}
			if d.IsDir() {
				name := d.Name()
				if p != root && (skipDirs[name] || strings.HasPrefix(name, ".")) {
					return fs.SkipDir
				}
				return nil
			}
			if kustomize.IsKustomizationFile(p) {
				add(p)
			}
			return nil
		})
	}
	for _, p := range fsys.Paths() {
		if kustomize.IsKustomizationFile(p) {
			add(p)
		}
	}
	sort.Strings(out)
	return out
}

// Reference is one entry in a kustomization that resolves to a target.
type Reference struct {
	// Kustomization is the file containing the entry.
	Kustomization string
	// Content is the kustomization's content the offsets refer to.
	Content []byte
	Ref     kustomize.Ref
}

// Resolve resolves ref, found in kustomization, to a local target using the
// semantics of its field: patches must be files; resources may also be
// kustomization directories.
func Resolve(kustomization string, ref kustomize.Ref, fsys resolve.FS) (string, error) {
	dir := filepath.Dir(kustomization)
	if ref.Field.IsPatch() {
		return resolve.File(dir, ref.Value, fsys)
	}
	return resolve.Resource(dir, ref.Value, fsys)
}

// References returns every entry, in every kustomization under roots, that
// resolves to target. Paths are compared after resolving symlinks, so a
// reference through a symlinked directory still matches. Files that do not
// parse are skipped. Results are ordered by file, then position.
func References(roots []string, target string, fsys FS) []Reference {
	want := canonical(target)
	var out []Reference
	for _, k := range KustomizationFiles(roots, fsys) {
		content, err := fsys.ReadFile(k)
		if err != nil {
			continue
		}
		f, err := kustomize.Parse(content)
		if err != nil {
			continue
		}
		for _, r := range f.Refs {
			got, err := Resolve(k, r, fsys)
			if err == nil && canonical(got) == want {
				out = append(out, Reference{Kustomization: k, Content: content, Ref: r})
			}
		}
	}
	return out
}

// Roots returns the directories to scan for a query about file: the given
// workspace roots that contain file, or, if none does, the nearest ancestor
// of file containing .git, or else file's own directory.
func Roots(workspaceRoots []string, file string) []string {
	var roots []string
	for _, r := range workspaceRoots {
		if within(file, r) {
			roots = append(roots, r)
		}
	}
	if len(roots) > 0 {
		// Nested roots would be scanned twice; keep the outermost.
		slices.Sort(roots)
		outer := roots[:1]
		for _, r := range roots[1:] {
			if !within(r, outer[len(outer)-1]) {
				outer = append(outer, r)
			}
		}
		return outer
	}
	for dir := filepath.Dir(file); ; dir = filepath.Dir(dir) {
		if fi, err := os.Stat(filepath.Join(dir, ".git")); err == nil && fi != nil {
			return []string{dir}
		}
		if parent := filepath.Dir(dir); parent == dir {
			break
		}
	}
	return []string{filepath.Dir(file)}
}

func within(path, root string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func canonical(p string) string {
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real
	}
	return filepath.Clean(p)
}

var _ FS = (*document.Store)(nil)
