package document

import (
	"sort"
	"unicode/utf8"
)

// Mapper converts between byte offsets and LSP positions (zero-based line,
// UTF-16 code unit character) for one immutable document snapshot.
//
// Lines are separated by "\n". A "\r" immediately before "\n" is treated as
// part of the line terminator, so positions never point between "\r" and "\n".
// Invalid UTF-8 bytes count as one UTF-16 code unit each.
type Mapper struct {
	content    []byte
	lineStarts []int // byte offset of the first byte of each line
}

// NewMapper indexes content. The slice must not be modified afterwards.
func NewMapper(content []byte) *Mapper {
	starts := []int{0}
	for i, b := range content {
		if b == '\n' {
			starts = append(starts, i+1)
		}
	}
	return &Mapper{content: content, lineStarts: starts}
}

// LineCount returns the number of lines (always at least 1).
func (m *Mapper) LineCount() int { return len(m.lineStarts) }

// lineBounds returns the byte range of line's content, excluding its terminator.
func (m *Mapper) lineBounds(line int) (start, end int) {
	start = m.lineStarts[line]
	if line+1 < len(m.lineStarts) {
		end = m.lineStarts[line+1] - 1 // drop '\n'
	} else {
		end = len(m.content)
	}
	if end > start && m.content[end-1] == '\r' {
		end--
	}
	return start, end
}

// Offset converts an LSP position to a byte offset. A character past the end
// of the line is clamped to the end of the line, as the LSP specification
// requires. ok is false when line is beyond the last line.
func (m *Mapper) Offset(line, character uint32) (offset int, ok bool) {
	if int64(line) >= int64(len(m.lineStarts)) {
		return 0, false
	}
	start, end := m.lineBounds(int(line))
	units := uint32(0)
	i := start
	for i < end {
		if units >= character {
			return i, true
		}
		r, size := utf8.DecodeRune(m.content[i:end])
		n := utf16Len(r, size)
		if units+n > character {
			// Position points into the middle of a surrogate pair: snap to
			// the start of the rune.
			return i, true
		}
		units += n
		i += size
	}
	return end, true
}

// Position converts a byte offset to an LSP position. Offsets are clamped to
// [0, len(content)]. An offset inside a multi-byte rune maps to that rune's start.
func (m *Mapper) Position(offset int) (line, character uint32) {
	if offset < 0 {
		offset = 0
	}
	if offset > len(m.content) {
		offset = len(m.content)
	}
	l := sort.Search(len(m.lineStarts), func(i int) bool { return m.lineStarts[i] > offset }) - 1
	start, end := m.lineBounds(l)
	if offset > end {
		offset = end
	}
	units := uint32(0)
	for i := start; i < offset; {
		r, size := utf8.DecodeRune(m.content[i:end])
		if i+size > offset {
			break
		}
		units += utf16Len(r, size)
		i += size
	}
	return uint32(l), units
}

// utf16Len is the number of UTF-16 code units for a decoded rune. Invalid
// bytes (RuneError with size 1) count as one unit.
func utf16Len(r rune, size int) uint32 {
	if r == utf8.RuneError && size <= 1 {
		return 1
	}
	if r >= 0x10000 {
		return 2
	}
	return 1
}
