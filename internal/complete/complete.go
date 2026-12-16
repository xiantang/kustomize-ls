// Package complete proposes local paths while editing a kustomization.
//
// Completion works on the raw line text, not the YAML tree, because the
// document is usually incomplete (e.g. "  - " or "  - ../ba") while typing.
package complete

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/xiantang/kustomize-ls/internal/kustomize"
)

// Context describes a path being typed.
type Context struct {
	Field kustomize.Field
	// Prefix is the typed part of the path, e.g. "../ba".
	Prefix string
	// Start is the byte offset where the final path segment begins; the
	// completion replaces Start..cursor.
	Start int
}

var (
	itemRE     = regexp.MustCompile(`^(\s*)-\s+(['"]?)([^'"\s#]*)$`)
	keyValueRE = regexp.MustCompile(`^(\s*)(?:-\s+)?([A-Za-z0-9_]+):\s+(['"]?)([^'"\s#]*)$`)
	keyLineRE  = regexp.MustCompile(`^(\s*)(?:-\s+)?([A-Za-z0-9_]+):`)
)

// listFields are top-level fields whose list items are paths.
var listFields = map[kustomize.Field]bool{
	kustomize.FieldResources: true, kustomize.FieldBases: true, kustomize.FieldComponents: true,
	kustomize.FieldCrds: true, kustomize.FieldConfigurations: true, kustomize.FieldGenerators: true,
	kustomize.FieldTransformers: true, kustomize.FieldValidators: true, kustomize.FieldPatchesStrategicMerge: true,
}

// nestedLists maps (top-level field, list key) to the path lists inside
// list items, e.g. configMapGenerator[].files.
var nestedLists = map[kustomize.Field]map[string]bool{
	kustomize.FieldConfigMapGenerator: {"files": true, "envs": true},
	kustomize.FieldSecretGenerator:    {"files": true, "envs": true},
	kustomize.FieldHelmCharts:         {"additionalValuesFiles": true},
}

// nestedKeys maps a top-level field to the keys whose scalar value is a path.
var nestedKeys = map[kustomize.Field]map[string]bool{
	kustomize.FieldPatches:            {"path": true},
	kustomize.FieldPatchesJson6902:    {"path": true},
	kustomize.FieldReplacements:       {"path": true},
	kustomize.FieldOpenAPI:            {"path": true},
	kustomize.FieldConfigMapGenerator: {"env": true},
	kustomize.FieldSecretGenerator:    {"env": true},
	kustomize.FieldHelmCharts:         {"valuesFile": true},
	kustomize.FieldHelmGlobals:        {"chartHome": true, "configHome": true},
}

// mapFields are top-level fields that are a single mapping, not a list of
// mappings, so their keys sit directly under the field.
var mapFields = map[kustomize.Field]bool{
	kustomize.FieldOpenAPI:     true,
	kustomize.FieldHelmGlobals: true,
}

// At reports whether offset is at the end of a path being typed in a path
// field, and if so describes it.
func At(content []byte, offset int) (Context, bool) {
	if offset < 0 || offset > len(content) {
		return Context{}, false
	}
	lineStart := strings.LastIndexByte(string(content[:offset]), '\n') + 1
	line := string(content[lineStart:offset])

	var indent int
	var typed string
	var field kustomize.Field
	if m := itemRE.FindStringSubmatch(line); m != nil {
		indent, typed = len(m[1]), m[3]
		top, parent, parentIndent := enclosing(content, lineStart, indent)
		switch {
		case parentIndent == 0 && listFields[kustomize.Field(parent)]:
			field = kustomize.Field(parent)
		case nestedLists[kustomize.Field(top)][parent]:
			field = kustomize.Field(top)
			if parent == "files" {
				if _, after, ok := strings.Cut(typed, "="); ok {
					typed = after // "key=path": complete the path part
				}
			}
		default:
			return Context{}, false
		}
	} else if m := keyValueRE.FindStringSubmatch(line); m != nil {
		indent, typed = len(m[1]), m[4]
		key := m[2]
		if indent == 0 {
			return Context{}, false
		}
		top, _, _ := enclosing(content, lineStart, indent)
		if !nestedKeys[kustomize.Field(top)][key] {
			return Context{}, false
		}
		field = kustomize.Field(top)
	} else {
		return Context{}, false
	}

	seg := strings.LastIndexByte(typed, '/') + 1
	return Context{Field: field, Prefix: typed, Start: offset - len(typed) + seg}, true
}

// enclosing scans upwards from the line starting at lineStart for the
// nearest key line that owns it (the parent) and the nearest top-level key
// (the top). A key owns lines indented more than itself, and also list items
// at its own indentation, which YAML allows ("resources:" then "- a").
func enclosing(content []byte, lineStart, indent int) (top, parent string, parentIndent int) {
	parentIndent = -1
	lines := strings.Split(strings.TrimPrefix(string(content[:lineStart]), "\ufeff"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.TrimRight(lines[i], "\r")
		if strings.TrimSpace(l) == "" || strings.HasPrefix(strings.TrimSpace(l), "#") {
			continue
		}
		m := keyLineRE.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		ind := len(m[1])
		isItem := strings.HasPrefix(strings.TrimSpace(l), "-")
		if parentIndent < 0 && (ind < indent || (ind == indent && !isItem)) {
			parent, parentIndent = m[2], ind
		}
		if ind == 0 && len(l) > 0 && l[0] != ' ' && l[0] != '-' {
			return m[2], parent, parentIndent
		}
	}
	return "", parent, parentIndent
}

// Candidate is one proposed path segment.
type Candidate struct {
	Name  string
	IsDir bool
}

// Candidates lists entries of the directory named by prefix (relative to
// kustomizationDir) whose names start with prefix's last segment. Hidden
// entries are listed only when that segment starts with ".". Directories
// come first. The kustomization file itself is never proposed.
func Candidates(kustomizationDir, self, prefix string) []Candidate {
	dirPart, base := "", prefix
	if i := strings.LastIndexByte(prefix, '/'); i >= 0 {
		dirPart, base = prefix[:i+1], prefix[i+1:]
	}
	dir := dirPart
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(kustomizationDir, dirPart)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []Candidate
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, base) || (strings.HasPrefix(name, ".") && !strings.HasPrefix(base, ".")) {
			continue
		}
		full := filepath.Join(dir, name)
		if full == filepath.Clean(self) {
			continue
		}
		isDir := e.IsDir()
		if e.Type()&os.ModeSymlink != 0 {
			if fi, err := os.Stat(full); err == nil {
				isDir = fi.IsDir()
			}
		}
		out = append(out, Candidate{Name: name, IsDir: isDir})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].IsDir != out[j].IsDir {
			return out[i].IsDir
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// KeyContext describes a key being typed where a path-valued key can go:
// in a list item ("  - pa" under "patches:") or directly under a mapping
// field ("  pa" under "openapi:").
type KeyContext struct {
	Field kustomize.Field
	// Prefix is the typed part of the key.
	Prefix string
	// Start is the byte offset where the key begins.
	Start int
	// Column is the key's column, which a list value's items are indented
	// from.
	Column int
	// Keys are the path-valued keys of Field that start with Prefix.
	Keys []Key
}

// Key is a proposed key.
type Key struct {
	Name string
	// List reports that the value is a list of paths, not a single path.
	List bool
}

var keyRE = regexp.MustCompile(`^(\s*)(-\s+)?([A-Za-z0-9_]*)$`)

// KeyAt reports whether offset is at the end of a (possibly empty) key being
// typed where a path-valued key of the enclosing field can go, so the key
// itself ("path") can be proposed before the path.
func KeyAt(content []byte, offset int) (KeyContext, bool) {
	if offset < 0 || offset > len(content) {
		return KeyContext{}, false
	}
	lineStart := strings.LastIndexByte(string(content[:offset]), '\n') + 1
	m := keyRE.FindStringSubmatch(string(content[lineStart:offset]))
	if m == nil {
		return KeyContext{}, false
	}
	// keyCol is where the key starts: after the dash for "- pa", at the
	// indentation for "    pa".
	indent, isItem, typed := len(m[1]), m[2] != "", m[3]
	keyCol := indent + len(m[2])
	if indent == 0 && !isItem {
		return KeyContext{}, false // a top-level key
	}
	top, parent, parentIndent := enclosing(content, lineStart, indent)
	field := kustomize.Field(top)
	switch {
	case mapFields[field]:
		// "  pa" directly under "openapi:".
		if isItem || !directlyUnderTop(content, lineStart, indent) {
			return KeyContext{}, false
		}
	case isItem:
		// "- pa" must be an item of the top-level field itself.
		if parent != top || parentIndent != 0 {
			return KeyContext{}, false
		}
	default:
		if !continuesItem(content, lineStart, keyCol) {
			return KeyContext{}, false
		}
	}
	var out []Key
	for k := range nestedKeys[field] {
		if strings.HasPrefix(k, typed) {
			out = append(out, Key{Name: k})
		}
	}
	if !mapFields[field] {
		for k := range nestedLists[field] {
			if strings.HasPrefix(k, typed) {
				out = append(out, Key{Name: k, List: true})
			}
		}
	}
	if len(out) == 0 {
		return KeyContext{}, false
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return KeyContext{Field: field, Prefix: typed, Start: offset - len(typed), Column: keyCol, Keys: out}, true
}

// directlyUnderTop reports whether the nearest line above lineStart that is
// indented less than indent is a top-level key, i.e. whether a key at indent
// is a direct child of that key (siblings at indent may sit in between).
func directlyUnderTop(content []byte, lineStart, indent int) bool {
	lines := strings.Split(string(content[:lineStart]), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.TrimRight(lines[i], "\r")
		t := strings.TrimSpace(l)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		if ind := len(l) - len(strings.TrimLeft(l, " ")); ind < indent {
			return ind == 0 && !strings.HasPrefix(t, "-")
		}
	}
	return false
}

// continuesItem reports whether the line starting at lineStart sits at the
// key column of an enclosing top-level list item ("  - target:" has key
// column 4), i.e. whether a key typed at keyCol is a sibling key of that item.
func continuesItem(content []byte, lineStart, keyCol int) bool {
	lines := strings.Split(string(content[:lineStart]), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.TrimRight(lines[i], "\r")
		t := strings.TrimSpace(l)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		ind := len(l) - len(strings.TrimLeft(l, " "))
		if ind >= keyCol {
			continue // deeper content of a sibling key
		}
		if !strings.HasPrefix(t, "-") {
			return false
		}
		rest := strings.TrimLeft(t[1:], " ")
		return ind+(len(t)-len(rest)) == keyCol
	}
	return false
}
