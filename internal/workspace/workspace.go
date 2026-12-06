// Package workspace finds kustomization files under workspace roots and
// answers "who references this file?" questions across them.
//
// Queries go through an Index, which caches scans and parses (see index.go);
// the package-level functions use no cache. Directory symlinks are not
// followed while scanning, so symlink loops cannot hang it.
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
// skipDirs are not scanned. It uses no cache.
func KustomizationFiles(roots []string, fsys FS) []string {
	return (*Index)(nil).KustomizationFiles(roots, fsys)
}

// KustomizationFiles is the cached form of the package-level function.
func (ix *Index) KustomizationFiles(roots []string, fsys FS) []string {
	seen := make(map[string]bool)
	var out []string
	add := func(p string) {
		p = filepath.Clean(p)
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	for _, root := range roots {
		for _, p := range ix.scan(root) {
			add(p)
		}
	}
	for _, p := range fsys.Paths() {
		if kustomize.IsKustomizationFile(p) {
			add(p)
		}
	}
	sort.Strings(out)
	return out
}

// walk lists the kustomization files under root, bounded by maxEntries.
func walk(root string) []string {
	var out []string
	entries := 0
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
			out = append(out, filepath.Clean(p))
		}
		return nil
	})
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
	if ref.Field.MustBeFile() {
		return resolve.File(dir, ref.Value, fsys)
	}
	return resolve.Resource(dir, ref.Value, fsys)
}

// References returns every entry, in every kustomization under roots, that
// resolves to target. Paths are compared after resolving symlinks, so a
// reference through a symlinked directory still matches. Files that do not
// parse are skipped. Results are ordered by file, then position.
func References(roots []string, target string, fsys FS) []Reference {
	return (*Index)(nil).References(roots, target, fsys)
}

// References is the cached form of the package-level function.
func (ix *Index) References(roots []string, target string, fsys FS) []Reference {
	want := canonical(target)
	var out []Reference
	for _, k := range ix.KustomizationFiles(roots, fsys) {
		content, f, err := ix.load(k, fsys)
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

// Within reports whether path is root or inside it, lexically.
func Within(path, root string) bool { return within(path, root) }

// Load returns the content and parse of a kustomization file, using the
// cache. Open buffers are always read live.
func (ix *Index) Load(path string, fsys FS) ([]byte, *kustomize.File, error) {
	return ix.load(path, fsys)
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

// Edge is a reference from one kustomization that includes another
// kustomization (through resources, bases, components, ...).
type Edge struct {
	Ref    kustomize.Ref
	Target string // the included kustomization file
}

// Edges returns the kustomizations that the kustomization at path includes
// directly. Unparseable or unreadable files have no edges.
func Edges(path string, fsys FS) []Edge { return (*Index)(nil).Edges(path, fsys) }

// Edges is the cached form of the package-level function.
func (ix *Index) Edges(path string, fsys FS) []Edge {
	_, f, err := ix.load(path, fsys)
	if err != nil {
		return nil
	}
	return edgesOf(path, f, fsys)
}

func edgesOf(path string, f *kustomize.File, fsys resolve.FS) []Edge {
	var out []Edge
	for _, r := range f.Refs {
		if !r.Field.IsKustomizationEdge() {
			continue
		}
		t, err := Resolve(path, r, fsys)
		if err == nil && kustomize.IsKustomizationFile(t) {
			out = append(out, Edge{Ref: r, Target: t})
		}
	}
	return out
}

// maxCycleNodes bounds one cycle search.
const maxCycleNodes = 10_000

// CycleThrough reports whether including next from start leads back to
// start. If so it returns the chain [start, next, ..., start]; otherwise
// nil. Kustomizations are identified by their symlink-resolved paths, and
// each is visited at most once, so the search always terminates.
func CycleThrough(start, next string, fsys FS) []string {
	return (*Index)(nil).CycleThrough(start, next, fsys)
}

// CycleThrough is the cached form of the package-level function.
func (ix *Index) CycleThrough(start, next string, fsys FS) []string {
	want := canonical(start)
	type node struct {
		path   string
		parent int
	}
	nodes := []node{{path: next, parent: -1}}
	visited := map[string]bool{canonical(next): true}
	for i := 0; i < len(nodes) && i < maxCycleNodes; i++ {
		if canonical(nodes[i].path) == want {
			var chain []string
			for j := i; j >= 0; j = nodes[j].parent {
				chain = append(chain, nodes[j].path)
			}
			slices.Reverse(chain)
			return append([]string{start}, chain...)
		}
		for _, e := range ix.Edges(nodes[i].path, fsys) {
			c := canonical(e.Target)
			if c == want || !visited[c] {
				visited[c] = true
				nodes = append(nodes, node{path: e.Target, parent: i})
			}
		}
	}
	return nil
}
