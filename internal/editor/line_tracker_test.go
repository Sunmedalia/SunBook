package editor

import (
	"testing"

	"sunbook/internal/text"
)

func TestLineTrackerInsertDeleteModifyAndMultiCursor(t *testing.T) {
	b := text.New("line0\nline1\nline2\nline3\nline4")
	lt := NewLineTracker(b.LineCount())

	// 1. Insert 2 blank lines at start of line 1 (col 0): line1..4 shift +2 intact.
	p := b.LineStart(1)
	b.Apply([]text.Edit{{Start: p, End: p, Text: "\n\n"}}, nil, nil)
	lt.ApplyBuffer(b)
	assertMap(t, lt, 0, 0, false)
	assertMap(t, lt, 1, -1, true)
	assertMap(t, lt, 2, -1, true)
	assertMap(t, lt, 3, 1, false)
	assertMap(t, lt, 6, 4, false)

	// 2. Press Enter with auto-indent at end of line0: line0 stays clean!
	eol0 := b.LineEnd(0)
	b.Apply([]text.Edit{{Start: eol0, End: eol0, Text: "\n\t"}}, nil, nil)
	lt.ApplyBuffer(b)
	assertMap(t, lt, 0, 0, false)
	assertMap(t, lt, 1, -1, true) // new indented line
	assertMap(t, lt, 4, 1, false)

	// 3. Edit inside current row 4 (original line1): row 4 becomes dirty, row 5 (orig line2) stays clean.
	p4 := b.LineStart(4) + 2
	b.Apply([]text.Edit{{Start: p4, End: p4, Text: "X"}}, nil, nil)
	lt.ApplyBuffer(b)
	assertMap(t, lt, 4, -1, true)
	assertMap(t, lt, 5, 2, false)
	assertMap(t, lt, 7, 4, false)

	// 4. Whole-line delete of row 5 (orig line2): row 6 (orig line3) shifts up to row 5 intact.
	s5, e5 := b.LineStart(5), b.LineStart(6)
	b.Apply([]text.Edit{{Start: s5, End: e5, Text: ""}}, nil, nil)
	lt.ApplyBuffer(b)
	assertMap(t, lt, 4, -1, true)
	assertMap(t, lt, 5, 3, false)
	assertMap(t, lt, 6, 4, false)
}

func assertMap(t *testing.T, lt *LineTracker, curRow, wantOrig int, wantDirty bool) {
	t.Helper()
	gotOrig, gotDirty := lt.MapRow(curRow)
	if gotDirty != wantDirty || (!wantDirty && gotOrig != wantOrig) {
		t.Fatalf("MapRow(%d) = (%d, %v), want (%d, %v)", curRow, gotOrig, gotDirty, wantOrig, wantDirty)
	}
}
