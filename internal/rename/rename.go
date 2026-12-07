// Package rename plans "rename file and its usages": moving the file or
// directory a kustomization entry names, and rewriting every entry in the
// workspace whose relative path changes because of the move.
//
// Planning is read-only. The editor applies the resulting edits and the
// file move (an LSP WorkspaceEdit), so nothing is changed on disk here.
package rename

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/xiantang/kustomize-ls/internal/kustomize"
	"github.com/xiantang/kustomize-ls/internal/resolve"
	"github.com/xiantang/kustomize-ls/internal/uri"
	"github.com/xiantang/kustomize-ls/internal/workspace"
)

// Edit replaces Content[Start:End] of a kustomization file with NewText.
type Edit struct {
	Start, End int
	NewText    string
}

// FileEdits are the edits to one kustomization file. Content is the text
// the offsets refer to.
type FileEdits struct {
	Path    string
	Content []byte
	Edits   []Edit
}

// Plan is a rename: move From to To, after applying Files.
type Plan struct {
	From, To string
	Files    []FileEdits
}

// Placeholder reports the range of ref's value without surrounding quotes,
// which is what the editor shows and replaces. It returns an error saying
// why when the entry can't be renamed (remote, or missing on disk).
func Placeholder(kustomization string, content []byte, ref kustomize.Ref) (start, end int, err error) {
	if _, err := source(kustomization, ref); err != nil {
		return 0, 0, err
	}
	start, end = ref.Start, ref.End
	if end-start >= 2 && (content[start] == '"' || content[start] == '\'') && content[end-1] == content[start] {
		start, end = start+1, end-1
	}
	return start, end, nil
}

// source returns the existing local path ref names.
func source(kustomization string, ref kustomize.Ref) (string, error) {
	from, err := workspace.EntryPath(kustomization, ref, ref.Value)
	if errors.Is(err, resolve.ErrRemote) {
		return "", errors.New("remote references can't be renamed")
	}
	if err != nil {
		return "", fmt.Errorf("can't rename %q: %w", ref.Value, err)
	}
	if ref.Field.IsFlux() {
		root, _ := workspace.SourceRoot(kustomization)
		if workspace.Canonical(from) == workspace.Canonical(root) {
			return "", errors.New("cannot rename the Git source root from a Flux entry")
		}
		if fi, err := os.Stat(from); err == nil && !fi.IsDir() {
			return "", resolve.ErrNotADir
		}
	}
	if _, err := os.Lstat(from); err != nil {
		return "", fmt.Errorf("can't rename %q: it does not exist on disk", ref.Value)
	}
	return from, nil
}

// New plans renaming the entry ref of kustomization to newValue, a path
// relative to the kustomization (like any entry). Every kustomization under
// roots whose entries point at, or into, the moved path is updated, as are
// the moved kustomizations' own entries pointing outside it.
func New(kustomization string, ref kustomize.Ref, newValue string, roots []string, fsys workspace.FS, ix *workspace.Index) (Plan, error) {
	from, err := source(kustomization, ref)
	if err != nil {
		return Plan{}, err
	}
	newValue = strings.TrimSpace(newValue)
	to, err := workspace.EntryPath(kustomization, ref, newValue)
	switch {
	case errors.Is(err, resolve.ErrExternalSource):
		return Plan{}, fmt.Errorf("%q is not covered by the copy rules of the ArtifactGenerator producing %s %q", newValue, ref.Source.Kind, ref.Source.Name)
	case errors.Is(err, resolve.ErrRemote):
		return Plan{}, errors.New("can't rename to a remote reference")
	case err != nil:
		return Plan{}, fmt.Errorf("invalid new name %q", newValue)
	case to == from:
		return Plan{}, errors.New("the new name is the same as the old one")
	}
	if _, err := os.Lstat(to); err == nil {
		return Plan{}, fmt.Errorf("%s already exists", newValue)
	}
	if workspace.Within(workspace.Canonical(to), workspace.Canonical(from)) {
		return Plan{}, errors.New("can't move a directory into itself")
	}
	files := ix.SourceFiles(roots, fsys)
	if !slices.Contains(files, kustomization) {
		files = append(files, kustomization)
	}
	plan := move(from, to, files, fsys, ix)
	if ref.Field.IsFlux() {
		base, _ := workspace.BaseDir(kustomization, ref)
		if _, ok := workspace.FluxValue(kustomization, ref, to, base); !ok {
			return Plan{}, fmt.Errorf("%q can't be expressed through %s %q", newValue, ref.Source.Kind, ref.Source.Name)
		}
	}
	return plan, nil
}

// Move plans the entry updates for moving the file or directory from to to
// by other means (e.g. a file explorer), without validating the move
// itself: the caller performs it.
func Move(from, to string, roots []string, fsys workspace.FS, ix *workspace.Index) Plan {
	if workspace.Within(workspace.Canonical(to), workspace.Canonical(from)) {
		return Plan{From: from, To: to}
	}
	return move(from, to, ix.SourceFiles(roots, fsys), fsys, ix)
}

func move(from, to string, files []string, fsys workspace.FS, ix *workspace.Index) Plan {
	cFrom, cTo := workspace.Canonical(from), workspace.Canonical(to)
	moved := func(p string) (string, bool) {
		if !workspace.Within(p, cFrom) {
			return p, false
		}
		rel, _ := filepath.Rel(cFrom, p)
		return filepath.Join(cTo, rel), true
	}
	plan := Plan{From: from, To: to}
	for _, k := range files {
		content, f, err := ix.Load(k, fsys)
		if err != nil || f == nil {
			continue
		}
		newK, kMoved := moved(workspace.Canonical(k))
		var edits []Edit
		for _, r := range f.Refs {
			p, err := workspace.EntryPath(k, r, r.Value)
			if err != nil {
				continue
			}
			newP, pMoved := moved(workspace.Canonical(p))
			var v string
			if r.Field.IsFlux() {
				// Flux values are paths inside the source artifact, not
				// relative to the file: moving the file changes nothing.
				base, err := workspace.BaseDir(k, r)
				if err != nil {
					continue
				}
				newBase, baseMoved := moved(workspace.Canonical(base))
				if r.Field == kustomize.FieldFluxPath {
					baseMoved = false
				}
				if !baseMoved && !pMoved {
					continue
				}
				var ok bool
				if v, ok = workspace.FluxValue(k, r, newP, newBase); !ok {
					continue // not expressible through the source, e.g. outside an ArtifactGenerator's copy rules
				}
			} else {
				if !kMoved && !pMoved {
					continue
				}
				v = rewrite(r.Value, filepath.Dir(newK), newP)
			}
			if v == r.Value {
				continue
			}
			edits = append(edits, Edit{Start: r.Start, End: r.End, NewText: quote(content[r.Start:r.End], v)})
		}
		if len(edits) > 0 {
			plan.Files = append(plan.Files, FileEdits{Path: k, Content: content, Edits: edits})
		}
	}
	return plan
}

// rewrite expresses target as an entry value from dir, in the style of old.
func rewrite(old, dir, target string) string {
	switch {
	case strings.HasPrefix(old, "file://"):
		return uri.FromPath(target)
	case filepath.IsAbs(old):
		return target
	}
	rel, err := filepath.Rel(dir, target)
	if err != nil {
		return target
	}
	rel = filepath.ToSlash(rel)
	if strings.HasPrefix(old, "./") && !strings.HasPrefix(rel, "../") {
		rel = "./" + rel
	}
	if strings.HasSuffix(old, "/") && !strings.HasSuffix(rel, "/") {
		rel += "/"
	}
	return rel
}

// quote renders value in the quoting style of the original token.
func quote(orig []byte, value string) string {
	if len(orig) >= 2 && orig[0] == orig[len(orig)-1] {
		switch orig[0] {
		case '\'':
			return "'" + strings.ReplaceAll(value, "'", "''") + "'"
		case '"':
			return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(value) + `"`
		}
	}
	if value == "" || strings.ContainsAny(value[:1], "-?:,[]{}#&*!|>'\"%@`") || strings.Contains(value, ": ") || strings.Contains(value, " #") {
		return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(value) + `"`
	}
	return value
}
