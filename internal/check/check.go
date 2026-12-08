// Package check finds problems in a kustomization file that Kustomize would
// reject, without rendering: malformed YAML, duplicate keys, missing local
// references, directories without (or with several) kustomization files,
// patches that name a directory, and circular includes.
package check

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/xiantang/kustomize-ls/internal/kustomize"
	"github.com/xiantang/kustomize-ls/internal/resolve"
	"github.com/xiantang/kustomize-ls/internal/workspace"
)

// Severity of a diagnostic.
type Severity int

const (
	Error Severity = iota + 1
	Warning
)

// Codes identify the kind of problem.
const (
	CodeSyntax          = "yaml-syntax"
	CodeDuplicateKey    = "duplicate-key"
	CodeNotFound        = "not-found"
	CodeNoKustomization = "no-kustomization"
	CodeAmbiguous       = "ambiguous-kustomization"
	CodeNotAFile        = "not-a-file"
	CodeCycle           = "cycle"
)

// Diagnostic is a problem at a byte range of the checked content.
type Diagnostic struct {
	Start, End int
	Severity   Severity
	Code       string
	Message    string
}

// Kustomization checks the kustomization at path with the given content.
// Remote references are not checked (offline). ix may be nil (no caching).
func Kustomization(path string, content []byte, fsys workspace.FS, ix *workspace.Index) []Diagnostic {
	f, err := kustomize.Parse(content)
	if err != nil {
		return []Diagnostic{syntax(content, err)}
	}

	var out []Diagnostic
	for _, d := range f.DuplicateKeys {
		out = append(out, Diagnostic{
			Start: d.Start, End: d.End, Severity: Error, Code: CodeDuplicateKey,
			Message: fmt.Sprintf("duplicate key %q: kustomize rejects this file", d.Value),
		})
	}

	dir := filepath.Dir(path)
	for _, r := range f.Refs {
		at := func(sev Severity, code, format string, args ...any) {
			out = append(out, Diagnostic{Start: r.Start, End: r.End, Severity: sev, Code: code, Message: fmt.Sprintf(format, args...)})
		}
		target, err := workspace.Resolve(path, r, fsys)
		switch {
		case errors.Is(err, resolve.ErrNotFound) && r.Field.MustBeDir():
			continue // kustomize creates chartHome/configHome when it pulls charts
		case errors.Is(err, resolve.ErrNotADir):
			at(Error, CodeNotAFile, "%s: %q is a file; this field needs a directory", r.Field, r.Value)
			continue
		case errors.Is(err, resolve.ErrNotFound):
			at(Error, CodeNotFound, "%s: %q not found", r.Field, r.Value)
			continue
		case errors.Is(err, resolve.ErrNoKustomization):
			at(Error, CodeNoKustomization, "%s: directory %q has no kustomization file (%s)", r.Field, r.Value, strings.Join(kustomize.FileNames(), ", "))
			continue
		case errors.Is(err, resolve.ErrIsDir):
			at(Error, CodeNotAFile, "%s: %q is a directory; this field needs a file", r.Field, r.Value)
			continue
		case err != nil:
			continue // remote or invalid: not checked offline
		}

		if !kustomize.IsKustomizationFile(target) || !r.Field.IsKustomizationEdge() {
			continue
		}
		if all := resolve.KustomizationFilesIn(filepath.Dir(target), fsys); len(all) > 1 {
			names := make([]string, len(all))
			for i, p := range all {
				names[i] = filepath.Base(p)
			}
			at(Error, CodeAmbiguous, "%s: directory %q has more than one kustomization file (%s); kustomize rejects this", r.Field, r.Value, strings.Join(names, ", "))
		}
		if chain := ix.CycleThrough(path, target, fsys); chain != nil {
			at(Error, CodeCycle, "%s: circular reference: %s", r.Field, describeChain(dir, chain))
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Start < out[j].Start })
	return out
}

var lineRE = regexp.MustCompile(`^yaml: line (\d+): `)

// syntax maps a YAML error to the line it names (or the first line).
func syntax(content []byte, err error) Diagnostic {
	msg := err.Error()
	line := 1
	if m := lineRE.FindStringSubmatch(msg); m != nil {
		line, _ = strconv.Atoi(m[1])
		msg = strings.TrimPrefix(msg, m[0])
	}
	msg = strings.TrimPrefix(msg, "yaml: ")
	start, end := lineRange(content, line)
	return Diagnostic{Start: start, End: end, Severity: Error, Code: CodeSyntax, Message: "invalid YAML: " + msg}
}

// lineRange returns the byte range of 1-based line's text, clamped to the
// content.
func lineRange(content []byte, line int) (int, int) {
	start := 0
	for l := 1; l < line && start < len(content); l++ {
		i := indexByte(content[start:], '\n')
		if i < 0 {
			start = len(content)
			break
		}
		start += i + 1
	}
	end := start
	for end < len(content) && content[end] != '\n' && content[end] != '\r' {
		end++
	}
	return start, end
}

func indexByte(b []byte, c byte) int {
	for i, x := range b {
		if x == c {
			return i
		}
	}
	return -1
}

// describeChain renders kustomization files as directories relative to dir:
// ". → ../b → ." for a two-node cycle.
func describeChain(dir string, chain []string) string {
	parts := make([]string, len(chain))
	for i, p := range chain {
		rel, err := filepath.Rel(dir, filepath.Dir(p))
		if err != nil {
			rel = filepath.Dir(p)
		}
		parts[i] = filepath.ToSlash(rel)
	}
	return strings.Join(parts, " → ")
}

func Flux(path string, content []byte, fsys workspace.FS) []Diagnostic {
	f, err := kustomize.ParseFlux(content)
	if err != nil {
		return []Diagnostic{syntax(content, err)}
	}
	var out []Diagnostic
	for _, r := range f.Refs {
		_, err := workspace.Resolve(path, r, fsys)
		if err != nil && !errors.Is(err, resolve.ErrRemote) && !errors.Is(err, resolve.ErrExternalSource) && workspace.LocalSource(r.Source) {
			out = append(out, Diagnostic{Start: r.Start, End: r.End, Severity: Warning, Code: "flux-source-path", Message: fmt.Sprintf("%s %q: %v (sourceRef may point to another repository)", r.Field, r.Value, err)})
		}
	}
	return out
}
