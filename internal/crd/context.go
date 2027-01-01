package crd

import (
	"regexp"
	"slices"
	"strings"
)

// CtxKind is the kind of completion context in a resource document.
type CtxKind int

const (
	CtxKey   CtxKind = iota + 1 // typing a mapping key
	CtxValue                    // typing the scalar value of a key
)

// Context describes the cursor position in a resource document. It is
// computed from the raw text, because documents are usually incomplete
// while typing.
type Context struct {
	Kind CtxKind
	// APIVersion and ResourceKind are read from the document's top-level
	// apiVersion and kind keys.
	APIVersion, ResourceKind string
	// Path lists the keys from the document root to the mapping that holds
	// the cursor. "[]" marks a list item.
	Path []string
	// Key is, for CtxValue (and KeyAt), the key whose value is typed.
	Key string
	// Prefix is the typed text, excluding an opening quote.
	Prefix string
	// Start and End delimit the token to replace, including quotes.
	// For a new key End is zero, so completion also inserts a colon.
	Start, End int
	// Present lists the keys already in the mapping (CtxKey), excluding
	// the one being typed.
	Present []string
}

// line is the structure of one source line.
type line struct {
	start   int // byte offset of the line
	text    string
	blank   bool  // empty or a comment
	indent  int   // column of the first non-space character
	dashes  []int // columns of "- " sequence markers
	content int   // column after the sequence markers
	key     string
	hasKey  bool
	keyEnd  int // column after the key token
	docSep  bool
	valueAt int // column where the value after "key:" starts
}

var keyRE = regexp.MustCompile(`^("(?:[^"\\]|\\.)*"|'(?:[^']|'')*'|[^\s#'"{}\[\],&*!|>%@` + "`" + `][^:#]*?)[ \t]*:(?:[ \t]+|$)`)

func parseLine(start int, text string) line {
	text = strings.TrimSuffix(text, "\r")
	l := line{start: start, text: text}
	if text == "---" || strings.HasPrefix(text, "--- ") || text == "..." {
		l.docSep, l.blank = true, true
		return l
	}
	i := 0
	for i < len(text) && text[i] == ' ' {
		i++
	}
	l.indent = i
	if i == len(text) || text[i] == '#' {
		l.blank = true
		return l
	}
	for i < len(text) && text[i] == '-' && (i+1 == len(text) || text[i+1] == ' ') {
		l.dashes = append(l.dashes, i)
		i++
		for i < len(text) && text[i] == ' ' {
			i++
		}
	}
	l.content = i
	if m := keyRE.FindStringSubmatch(text[i:]); m != nil {
		l.key, l.hasKey = unquote(m[1]), true
		l.keyEnd = i + len(m[1])
		l.valueAt = i + len(m[0])
	}
	return l
}

func unquote(s string) string {
	if len(s) < 2 || (s[0] != '"' && s[0] != '\'') || s[len(s)-1] != s[0] {
		return s
	}
	if s[0] == '\'' {
		return strings.ReplaceAll(s[1:len(s)-1], "''", "'")
	}
	return s[1 : len(s)-1]
}

// document returns the lines of the YAML document containing offset, and
// the index of the line containing offset among them. offset must be within
// content; its end counts as part of the last line.
func document(content []byte, offset int) (lines []line, cur int) {
	text := string(content)
	start := 0
	var all []line
	curAll := -1
	for start <= len(text) {
		end := strings.IndexByte(text[start:], '\n')
		if end < 0 {
			end = len(text) - start
		}
		if curAll < 0 && offset <= start+end {
			curAll = len(all)
		}
		all = append(all, parseLine(start, text[start:start+end]))
		start += end + 1
	}
	lo, hi := curAll, curAll
	for lo > 0 && !all[lo-1].docSep {
		lo--
	}
	if all[curAll].docSep {
		return nil, -1
	}
	for hi+1 < len(all) && !all[hi+1].docSep {
		hi++
	}
	return all[lo : hi+1], curAll - lo
}

// header reads the top-level apiVersion and kind of a document.
func header(lines []line) (apiVersion, kind string) {
	for _, l := range lines {
		if l.blank || l.indent != 0 || len(l.dashes) > 0 || !l.hasKey {
			continue
		}
		v := strings.TrimSpace(l.text[l.valueAt:])
		if i := strings.Index(v, " #"); i >= 0 {
			v = strings.TrimSpace(v[:i])
		}
		v = unquote(v)
		switch l.key {
		case "apiVersion":
			apiVersion = v
		case "kind":
			kind = v
		}
	}
	return apiVersion, kind
}

// pathTo returns the keys leading to the mapping at column col that holds
// line cur. If the line itself starts list items, those are part of the
// path. ok is false when the structure above is not understood.
func pathTo(lines []line, cur, col int) (path []string, ok bool) {
	var rev []string
	need, inSeq := col, false
	if d := lines[cur].dashes; len(d) > 0 && lines[cur].content == col {
		for range d {
			rev = append(rev, "[]")
		}
		need, inSeq = d[0], true
	}
	for i := cur - 1; i >= 0 && (inSeq || need > 0); i-- {
		l := lines[i]
		if l.blank {
			continue
		}
		owner := func() {
			rev = append(rev, l.key)
			if len(l.dashes) > 0 {
				for range l.dashes {
					rev = append(rev, "[]")
				}
				need, inSeq = l.dashes[0], true
			} else {
				need, inSeq = l.content, false
			}
		}
		switch {
		case l.indent > need:
			// Nested content of an earlier sibling.
		case !inSeq && l.indent == need:
			// A sibling key, or a sibling's compact list.
		case inSeq && l.indent == need && len(l.dashes) > 0:
			// An earlier item of the same list.
		case inSeq && l.hasKey && l.content <= need:
			owner()
		case !inSeq && len(l.dashes) > 0 && l.content == need:
			// The first line of the list item whose mapping holds the cursor.
			for range l.dashes {
				rev = append(rev, "[]")
			}
			need, inSeq = l.dashes[0], true
		case !inSeq && l.hasKey && l.content < need:
			owner()
		default:
			return nil, false
		}
	}
	if inSeq || need > 0 {
		return nil, false
	}
	for i := len(rev) - 1; i >= 0; i-- {
		path = append(path, rev[i])
	}
	return path, true
}

// siblings lists the keys of the mapping at column col that holds line cur,
// excluding line cur.
func siblings(lines []line, cur, col int) []string {
	var out []string
	if len(lines[cur].dashes) == 0 || lines[cur].content != col {
		for i := cur - 1; i >= 0; i-- {
			l := lines[i]
			if l.blank || l.indent > col {
				continue
			}
			if l.content == col && l.hasKey && (l.indent == col || len(l.dashes) > 0) {
				out = append(out, l.key)
				if l.indent < col {
					break // first line of the list item
				}
				continue
			}
			if l.indent < col {
				break
			}
		}
	}
	slices.Reverse(out) // source order
	for i := cur + 1; i < len(lines); i++ {
		l := lines[i]
		if l.blank || l.indent > col {
			continue
		}
		if l.indent < col {
			break
		}
		if len(l.dashes) == 0 && l.hasKey {
			out = append(out, l.key)
		}
	}
	return out
}

var (
	valueTokenRE  = regexp.MustCompile(`^("(?:[^"\\]|\\.)*"|'(?:[^']|'')*'|[^'"#\s\[\]{},]+)`)
	typingKeyRE   = regexp.MustCompile(`^[A-Za-z0-9_.$/-]*$`)
	typingValueRE = regexp.MustCompile(`^['"]?([^'"#\s]*)$`)
)

// At reports the completion context at offset in a resource document.
func At(content []byte, offset int) (Context, bool) {
	if offset < 0 || offset > len(content) {
		return Context{}, false
	}
	lines, cur := document(content, offset)
	if cur < 0 {
		return Context{}, false
	}
	l := lines[cur]
	col := offset - l.start
	if col > len(l.text) {
		return Context{}, false
	}
	before := l.text[:col]
	apiVersion, kind := header(lines)
	ctx := Context{APIVersion: apiVersion, ResourceKind: kind}

	if l.hasKey && col >= l.valueAt && l.valueAt > 0 {
		if strings.HasSuffix(before, ":") {
			return Context{}, false // no space after the colon yet
		}
		m := typingValueRE.FindStringSubmatch(before[l.valueAt:])
		if m == nil {
			return Context{}, false
		}
		path, ok := pathTo(lines, cur, l.content)
		if !ok {
			return Context{}, false
		}
		ctx.Kind, ctx.Path, ctx.Key = CtxValue, path, l.key
		ctx.Prefix, ctx.Start = m[1], l.start+l.valueAt
		// Replace the rest of an existing token, including paired quotes,
		// without consuming trailing spaces or comments.
		token := valueTokenRE.FindString(l.text[l.valueAt:])
		ctx.End = max(offset, ctx.Start+len(token))
		return ctx, true
	}
	if l.blank && strings.TrimSpace(before) == "" && !l.docSep {
		l.content = col // an empty line: the key will start here
		l.indent = col
		lines[cur] = l
	} else if typed := before[min(l.content, col):]; col < l.content || !typingKeyRE.MatchString(typed) {
		return Context{}, false
	}
	path, ok := pathTo(lines, cur, l.content)
	if !ok {
		return Context{}, false
	}
	ctx.Kind, ctx.Path = CtxKey, path
	ctx.Prefix = before[l.content:]
	ctx.Start = offset - len(ctx.Prefix)
	if l.hasKey {
		ctx.End = l.start + l.keyEnd
	}
	ctx.Present = siblings(lines, cur, l.content)
	return ctx, true
}

// KeyAt reports the key token under offset, with the path of the mapping
// that holds it.
func KeyAt(content []byte, offset int) (Context, bool) {
	if offset < 0 || offset > len(content) {
		return Context{}, false
	}
	lines, cur := document(content, offset)
	if cur < 0 {
		return Context{}, false
	}
	l := lines[cur]
	col := offset - l.start
	if !l.hasKey || col < l.content || col > l.keyEnd {
		return Context{}, false
	}
	path, ok := pathTo(lines, cur, l.content)
	if !ok {
		return Context{}, false
	}
	apiVersion, kind := header(lines)
	return Context{
		Kind: CtxValue, APIVersion: apiVersion, ResourceKind: kind,
		Path: path, Key: l.key, Start: l.start + l.content, End: l.start + l.keyEnd,
	}, true
}
