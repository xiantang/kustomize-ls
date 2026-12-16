package workspace

import (
	"context"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/xiantang/kustomize-ls/internal/kustomize"
	"github.com/xiantang/kustomize-ls/internal/resolve"
)

// Flux sources come in two flavours here:
//
//   - GitRepository (or an unknown/omitted kind, OCIRepository, Bucket):
//     paths are resolved against the enclosing Git root. For OCIRepository
//     and Bucket that is a guess (the artifact is often pushed from the same
//     repo), so a missing path is not reported; see LocalSource.
//   - ExternalArtifact: produced by an ArtifactGenerator found under the Git
//     root, whose directory copy rules map artifact paths back to the repo.

// LocalSource reports whether a Flux sourceRef is expected to be the local
// Git repository, so a path that doesn't resolve is worth a warning.
func LocalSource(src kustomize.SourceRef) bool {
	return src.Kind == "" || src.Kind == "GitRepository" || src.Kind == "ExternalArtifact"
}

// fluxLocal maps rel, a slash path inside the artifact of src ("" is its
// root), to a path on disk. root is the Git root of file, the file holding
// the Flux object.
func fluxLocal(root, file string, src kustomize.SourceRef, rel string) (string, error) {
	if src.Kind != "ExternalArtifact" {
		return filepath.Join(root, filepath.FromSlash(rel)), nil
	}
	art, ok := artifacts.find(root, file, src)
	if !ok {
		return "", resolve.ErrExternalSource
	}
	c, ok := bestCopy(art, rel)
	if !ok {
		return "", resolve.ErrExternalSource
	}
	return filepath.Join(root, filepath.FromSlash(c.Dir), filepath.FromSlash(relSlash(c.Dest, rel))), nil
}

// fluxArtifact is the inverse of fluxLocal: the artifact path at which the
// local path p appears, if any.
func fluxArtifact(root, file string, src kustomize.SourceRef, p string) (string, bool) {
	r, err := filepath.Rel(root, p)
	if err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
		return "", false
	}
	r = filepath.ToSlash(r)
	if r == "." {
		r = ""
	}
	if src.Kind != "ExternalArtifact" {
		return r, true
	}
	art, ok := artifacts.find(root, file, src)
	if !ok {
		return "", false
	}
	best, found := "", false
	for _, c := range art.Copies {
		if c.Source.Kind != "GitRepository" || !withinSlash(r, c.Dir) {
			continue
		}
		cand := path.Join(c.Dest, relSlash(c.Dir, r))
		// A more specific rule may shadow this one: check the round trip.
		if back, ok := bestCopy(art, cand); ok && back.Dir == c.Dir && back.Dest == c.Dest {
			if !found || len(c.Dir) > len(best) {
				best, found = cand, true
			}
		}
	}
	return best, found
}

// bestCopy returns the copy rule of a that provides artifact path rel: the
// one with the longest destination containing rel, the last one on ties
// (later copies overwrite earlier ones). Only rules copying from a
// GitRepository can be mapped to the local repo.
func bestCopy(a kustomize.Artifact, rel string) (kustomize.Copy, bool) {
	var best kustomize.Copy
	found := false
	for _, c := range a.Copies {
		if c.Source.Kind != "GitRepository" || !withinSlash(rel, c.Dest) {
			continue
		}
		if !found || len(c.Dest) >= len(best.Dest) {
			best, found = c, true
		}
	}
	return best, found
}

// withinSlash reports whether slash path p is dir or below it ("" is the root).
func withinSlash(p, dir string) bool {
	return dir == "" || p == dir || strings.HasPrefix(p, dir+"/")
}

// relSlash returns p relative to dir, given withinSlash(p, dir).
func relSlash(dir, p string) string {
	if dir == "" {
		return p
	}
	return strings.TrimPrefix(strings.TrimPrefix(p, dir), "/")
}

// artifactIndex caches the ArtifactGenerator artifacts found under each Git
// root. The file list is rescanned at most every rescanAfter; files are
// re-parsed when their size or modification time changes.
type artifactIndex struct {
	mu    sync.Mutex
	roots map[string]*rootArtifacts
}

type rootArtifacts struct {
	scanned time.Time
	files   map[string]artifactFile
}

type artifactFile struct {
	size    int64
	modTime time.Time
	arts    []kustomize.Artifact
}

const rescanAfter = 3 * time.Second

var artifacts = &artifactIndex{roots: make(map[string]*rootArtifacts)}

// find returns the artifact src names, generated under root. Several
// clusters of one repo often declare generators with the same name and
// namespace; the one whose file is closest to file (the Flux object
// referencing it) wins, then the first by path.
func (ix *artifactIndex) find(root, file string, src kustomize.SourceRef) (kustomize.Artifact, bool) {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	ra := ix.roots[root]
	if ra == nil || time.Since(ra.scanned) > rescanAfter {
		ra = ix.scan(root, ra)
		ix.roots[root] = ra
	}
	var best kustomize.Artifact
	bestPath, bestScore, found := "", -1, false
	for p, f := range ra.files {
		for _, a := range f.arts {
			if a.Name != src.Name || (src.Namespace != "" && a.Namespace != "" && a.Namespace != src.Namespace) {
				continue
			}
			score := commonDirs(filepath.Dir(p), filepath.Dir(file))
			if score > bestScore || score == bestScore && p < bestPath {
				best, bestPath, bestScore, found = a, p, score, true
			}
			break
		}
	}
	return best, found
}

// commonDirs counts the leading path elements a and b share.
func commonDirs(a, b string) int {
	as := strings.Split(filepath.ToSlash(a), "/")
	bs := strings.Split(filepath.ToSlash(b), "/")
	n := 0
	for n < len(as) && n < len(bs) && as[n] == bs[n] {
		n++
	}
	return n
}

func (ix *artifactIndex) scan(root string, old *rootArtifacts) *rootArtifacts {
	ra := &rootArtifacts{scanned: time.Now(), files: make(map[string]artifactFile)}
	for _, p := range walk(context.Background(), root) {
		if !kustomize.IsYAML(p) || kustomize.IsKustomizationFile(p) {
			continue
		}
		fi, err := os.Stat(p)
		if err != nil || !fi.Mode().IsRegular() || fi.Size() > 1<<20 {
			continue
		}
		if old != nil {
			if f, ok := old.files[p]; ok && f.size == fi.Size() && f.modTime.Equal(fi.ModTime()) {
				ra.files[p] = f
				continue
			}
		}
		f := artifactFile{size: fi.Size(), modTime: fi.ModTime()}
		if content, err := os.ReadFile(p); err == nil && kustomize.HasArtifactGenerator(content) {
			if parsed, err := kustomize.ParseFlux(content); err == nil {
				f.arts = parsed.Artifacts
			}
		}
		ra.files[p] = f
	}
	return ra
}
