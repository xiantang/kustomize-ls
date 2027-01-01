// Package workspace finds kustomization files under workspace roots and
// answers "who references this file?" questions across them.
//
// Queries go through an Index, which caches scans and parses (see index.go);
// the package-level functions use no cache. Directory symlinks are not
// followed while scanning, so symlink loops cannot hang it.
package workspace

import (
	"context"
	"io/fs"
	"os"
	"path"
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
	return ix.KustomizationFilesContext(context.Background(), roots, fsys)
}

func (ix *Index) KustomizationFilesContext(ctx context.Context, roots []string, fsys FS) []string {
	return ix.sources(ctx, roots, fsys, false)
}

func (ix *Index) SourceFiles(ctx context.Context, roots []string, fsys FS) []string {
	return ix.sources(ctx, roots, fsys, true)
}

func (ix *Index) sources(ctx context.Context, roots []string, fsys FS, flux bool) []string {
	seen := make(map[string]bool)
	var out []string
	add := func(p string) {
		p = filepath.Clean(p)
		if !kustomize.IsKustomizationFile(p) {
			if !flux || !kustomize.IsYAML(p) {
				return
			}
			_, f, err := ix.load(p, fsys)
			if err != nil || f == nil {
				return
			}
		}
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	for _, root := range roots {
		for _, p := range ix.scan(ctx, root) {
			if ctx.Err() != nil {
				return nil
			}
			add(p)
		}
	}
	for _, p := range fsys.Paths() {
		if ctx.Err() != nil {
			return nil
		}
		add(p)
	}
	sort.Strings(out)
	return out
}

// walk lists the kustomization files under root, bounded by maxEntries.
func walk(ctx context.Context, root string) []string {
	return walkWith(ctx, root, filepath.WalkDir)
}

func walkWith(ctx context.Context, root string, walkDir func(string, fs.WalkDirFunc) error) []string {
	var out []string
	entries := 0
	_ = walkDir(root, func(p string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return fs.SkipAll
		}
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
		if kustomize.IsKustomizationFile(p) || kustomize.IsYAML(p) {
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
	if ref.Field.IsFlux() {
		p, err := EntryPath(kustomization, ref, ref.Value)
		if err != nil {
			return "", err
		}
		switch fsys.Kind(p) {
		case document.KindDir:
			if ks := resolve.KustomizationFilesIn(p, fsys); len(ks) > 0 {
				return ks[0], nil
			}
			return p, nil
		case document.KindFile:
			return "", resolve.ErrNotADir
		}
		return "", resolve.ErrNotFound
	}
	dir := filepath.Dir(kustomization)
	if ref.Field.MustBeFile() {
		return resolve.File(dir, ref.Value, fsys)
	}
	if ref.Field.MustBeDir() {
		return resolve.Dir(dir, ref.Value, fsys)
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
	return ix.ReferencesContext(context.Background(), roots, target, fsys)
}

func (ix *Index) ReferencesContext(ctx context.Context, roots []string, target string, fsys FS) []Reference {
	want := Canonical(target)
	var out []Reference
	for _, k := range ix.SourceFiles(ctx, roots, fsys) {
		if ctx.Err() != nil {
			return nil
		}
		content, f, err := ix.load(k, fsys)
		if err != nil || f == nil {
			continue
		}
		for _, r := range f.Refs {
			if ctx.Err() != nil {
				return nil
			}
			got, err := Resolve(k, r, fsys)
			if err == nil && (Canonical(got) == want || r.Field == kustomize.FieldFluxPath && fsys.Kind(got) == document.KindDir && within(want, Canonical(got))) {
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
	if root, ok := SourceRoot(file); ok {
		return []string{root}
	}
	return []string{filepath.Dir(file)}
}

func SourceRoot(file string) (string, bool) {
	for dir := filepath.Dir(file); ; dir = filepath.Dir(dir) {
		if fi, err := os.Stat(filepath.Join(dir, ".git")); err == nil && fi != nil {
			return dir, true
		}
		if parent := filepath.Dir(dir); parent == dir {
			return "", false
		}
	}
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

// Canonical resolves symlinks in the longest existing prefix of p, so paths
// that don't exist yet (the rename target, broken entries) compare
// consistently with ones that do.
func Canonical(p string) string { return canonical(p, filepath.EvalSymlinks) }

func canonical(p string, evalSymlinks func(string) (string, error)) string {
	p = filepath.Clean(p)
	var rest []string
	for {
		if real, err := evalSymlinks(p); err == nil {
			return filepath.Join(append([]string{real}, rest...)...)
		}
		parent := filepath.Dir(p)
		if parent == p {
			// Even the root doesn't resolve, e.g. a missing Windows drive.
			return filepath.Join(append([]string{p}, rest...)...)
		}
		rest = append([]string{filepath.Base(p)}, rest...)
		p = parent
	}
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
	if err != nil || f == nil {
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
	want := Canonical(start)
	type node struct {
		path   string
		parent int
	}
	nodes := []node{{path: next, parent: -1}}
	visited := map[string]bool{Canonical(next): true}
	for i := 0; i < len(nodes) && i < maxCycleNodes; i++ {
		if Canonical(nodes[i].path) == want {
			var chain []string
			for j := i; j >= 0; j = nodes[j].parent {
				chain = append(chain, nodes[j].path)
			}
			slices.Reverse(chain)
			return append([]string{start}, chain...)
		}
		for _, e := range ix.Edges(nodes[i].path, fsys) {
			c := Canonical(e.Target)
			if c == want || !visited[c] {
				visited[c] = true
				nodes = append(nodes, node{path: e.Target, parent: i})
			}
		}
	}
	return nil
}

// BaseDir returns the directory against which the entry is interpreted:
// the kustomization's directory, the Git source root for Flux spec.path, or
// the directory spec.path points at for Flux components.
func BaseDir(file string, r kustomize.Ref) (string, error) {
	if !r.Field.IsFlux() {
		return filepath.Dir(file), nil
	}
	root, ok := SourceRoot(file)
	if !ok {
		return "", resolve.ErrNoSourceRoot
	}
	if r.Field == kustomize.FieldFluxComponents {
		base, err := fluxRel(kustomize.Ref{Field: kustomize.FieldFluxPath}, r.Base)
		if err != nil {
			return "", err
		}
		return fluxLocal(root, file, r.Source, base)
	}
	return root, nil
}

// EntryPath returns the local path the entry value of r (in file) names,
// without checking that it exists.
func EntryPath(file string, r kustomize.Ref, value string) (string, error) {
	if !r.Field.IsFlux() {
		return resolve.LocalPath(filepath.Dir(file), value)
	}
	root, ok := SourceRoot(file)
	if !ok {
		return "", resolve.ErrNoSourceRoot
	}
	rel, err := fluxRel(r, value)
	if err != nil {
		return "", err
	}
	target, err := fluxLocal(root, file, r.Source, rel)
	if err != nil {
		return "", err
	}
	if !within(target, root) || !within(Canonical(target), Canonical(root)) {
		return "", resolve.ErrInvalid
	}
	return target, nil
}

// fluxRel returns the slash path inside the source artifact that value
// names: spec.path is relative to the artifact root, components to
// spec.path (r.Base). "" is the artifact root.
func fluxRel(r kustomize.Ref, value string) (string, error) {
	if _, err := resolve.FluxPath("/", value); err != nil {
		return "", err
	}
	value = filepath.ToSlash(strings.TrimSpace(value))
	if r.Field != kustomize.FieldFluxComponents {
		return strings.TrimPrefix(path.Clean("/"+value), "/"), nil
	}
	if value == "" || path.IsAbs(value) {
		return "", resolve.ErrInvalid
	}
	base := strings.TrimPrefix(path.Clean("/"+filepath.ToSlash(r.Base)), "/")
	j := path.Join(base, value)
	switch {
	case j == ".":
		return "", nil
	case j == ".." || strings.HasPrefix(j, "../"):
		return "", resolve.ErrInvalid
	}
	return j, nil
}

// FluxValue returns the value that makes the Flux entry r of file name
// target, in the style of its current value. base is where the object's
// spec.path points (used for components, which are relative to it). It
// fails when target is not reachable through r's source, e.g. outside the
// copy rules of an ExternalArtifact.
func FluxValue(file string, r kustomize.Ref, target, base string) (string, bool) {
	root, ok := SourceRoot(file)
	if !ok {
		return "", false
	}
	t, ok := fluxArtifact(Canonical(root), file, r.Source, Canonical(target))
	if !ok {
		return "", false
	}
	old := strings.TrimSpace(r.Value)
	var v string
	if r.Field == kustomize.FieldFluxComponents {
		b, ok := fluxArtifact(Canonical(root), file, r.Source, Canonical(base))
		if !ok {
			return "", false
		}
		rel, _ := filepath.Rel("/"+b, "/"+t) // can't fail: both are rooted
		v = filepath.ToSlash(rel)
		if strings.HasPrefix(old, "./") && !strings.HasPrefix(v, "../") {
			v = "./" + v
		}
	} else {
		switch {
		case strings.HasPrefix(old, "/"):
			v = "/" + t
		case strings.HasPrefix(old, "./") || old == "." || t == "":
			v = "./" + t
		default:
			v = t
		}
	}
	if strings.HasSuffix(old, "/") && !strings.HasSuffix(v, "/") {
		v += "/"
	}
	return v, true
}
