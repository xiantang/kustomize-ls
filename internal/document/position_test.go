package document

import "testing"

func TestOffsetAndPosition(t *testing.T) {
	// Line 0: "ab"       bytes 0..2, '\n' at 2
	// Line 1: "日本x"     日(3B) 本(3B) x(1B) = bytes 3..10, '\n' at 10
	// Line 2: "😀y"      😀(4B, 2 UTF-16 units) y = bytes 11..16, "\r\n" at 16,17
	// Line 3: "z"        byte 18
	content := []byte("ab\n日本x\n😀y\r\nz")
	m := NewMapper(content)
	if m.LineCount() != 4 {
		t.Fatalf("LineCount = %d, want 4", m.LineCount())
	}

	cases := []struct {
		line, char uint32
		offset     int
	}{
		{0, 0, 0},
		{0, 1, 1},
		{0, 2, 2},
		{0, 99, 2}, // clamped to end of line
		{1, 0, 3},
		{1, 1, 6},  // after 日
		{1, 2, 9},  // after 本
		{1, 3, 10}, // after x
		{2, 0, 11},
		{2, 1, 11}, // inside surrogate pair: snap to rune start
		{2, 2, 15}, // after 😀
		{2, 3, 16}, // after y, before \r
		{2, 4, 16}, // clamped: never between \r and \n
		{3, 0, 18},
		{3, 1, 19},
	}
	for _, c := range cases {
		got, ok := m.Offset(c.line, c.char)
		if !ok || got != c.offset {
			t.Errorf("Offset(%d,%d) = %d,%v; want %d", c.line, c.char, got, ok, c.offset)
		}
	}

	if _, ok := m.Offset(4, 0); ok {
		t.Error("Offset past last line should fail")
	}

	pos := []struct {
		offset     int
		line, char uint32
	}{
		{0, 0, 0},
		{2, 0, 2},
		{3, 1, 0},
		{6, 1, 1},
		{7, 1, 1}, // inside 本: maps to its start
		{10, 1, 3},
		{15, 2, 2},
		{16, 2, 3},
		{17, 2, 3}, // the '\r\n' terminator maps to end of line
		{18, 3, 0},
		{19, 3, 1},
		{-5, 0, 0},
		{999, 3, 1},
	}
	for _, c := range pos {
		l, ch := m.Position(c.offset)
		if l != c.line || ch != c.char {
			t.Errorf("Position(%d) = %d:%d; want %d:%d", c.offset, l, ch, c.line, c.char)
		}
	}
}

func TestRoundTripEveryRuneBoundary(t *testing.T) {
	content := []byte("a: 'é😀ü'\r\n- \"日本\"\n\n𝄞 end")
	m := NewMapper(content)
	for off := 0; off <= len(content); off++ {
		l, c := m.Position(off)
		back, ok := m.Offset(l, c)
		if !ok {
			t.Fatalf("Offset(%d,%d) failed for offset %d", l, c, off)
		}
		if back > off {
			t.Errorf("offset %d -> %d:%d -> %d (moved forward)", off, l, c, back)
		}
	}
}

func TestEmptyAndInvalidUTF8(t *testing.T) {
	m := NewMapper(nil)
	if off, ok := m.Offset(0, 5); !ok || off != 0 {
		t.Errorf("empty Offset = %d,%v", off, ok)
	}
	if l, c := m.Position(0); l != 0 || c != 0 {
		t.Errorf("empty Position = %d:%d", l, c)
	}

	m = NewMapper([]byte{'a', 0xff, 'b'})
	if off, _ := m.Offset(0, 2); off != 2 {
		t.Errorf("invalid byte should count as one unit, got offset %d", off)
	}
	if _, c := m.Position(3); c != 3 {
		t.Errorf("Position(3) char = %d, want 3", c)
	}
}

func TestTrailingNewline(t *testing.T) {
	m := NewMapper([]byte("a\n"))
	if m.LineCount() != 2 {
		t.Fatalf("LineCount = %d, want 2", m.LineCount())
	}
	if off, ok := m.Offset(1, 0); !ok || off != 2 {
		t.Errorf("Offset(1,0) = %d,%v", off, ok)
	}
}
