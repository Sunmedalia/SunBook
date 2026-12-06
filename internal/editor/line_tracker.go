package editor

import (
	"sort"
	"strings"

	"sunbook/internal/text"
)

// lineRun maps a contiguous range of unchanged buffer lines:
// current rows [CurStart, CurStart+Len) correspond 1:1 to original rows [OrigStart, OrigStart+Len).
type lineRun struct {
	CurStart  int
	OrigStart int
	Len       int
}

// LineTracker tracks which rows of a dirty Buffer still correspond unmodified
// to rows of a baseline snapshot (such as a saved-on-disk git blame result).
// Memory and query cost scale with the number of edited hunks O(H) / O(log H),
// never with total file line count.
type LineTracker struct {
	runs []lineRun
}

// NewLineTracker initializes a 1:1 identity mapping for lineCount baseline lines.
func NewLineTracker(lineCount int) *LineTracker {
	if lineCount <= 0 {
		return &LineTracker{}
	}
	return &LineTracker{
		runs: []lineRun{{CurStart: 0, OrigStart: 0, Len: lineCount}},
	}
}

// MapRow maps current buffer row curRow back to its baseline row index.
// When curRow was inserted or modified since the baseline, dirty is true.
func (lt *LineTracker) MapRow(curRow int) (origRow int, dirty bool) {
	if lt == nil || len(lt.runs) == 0 || curRow < 0 {
		return -1, true
	}
	// First run with CurStart > curRow; the candidate is i-1.
	i := sort.Search(len(lt.runs), func(i int) bool {
		return lt.runs[i].CurStart > curRow
	})
	if i == 0 {
		return -1, true
	}
	r := lt.runs[i-1]
	if curRow < r.CurStart+r.Len {
		return r.OrigStart + (curRow - r.CurStart), false
	}
	return -1, true
}

// ApplyBuffer updates lt from b.LastEdits and b.LastRemoved using b's current
// (post-edit) coordinates.
func (lt *LineTracker) ApplyBuffer(b *text.Buffer) {
	if lt == nil || b == nil || len(b.LastEdits) == 0 || len(b.LastRemoved) != len(b.LastEdits) {
		return
	}
	byteDelta := 0
	for i, e := range b.LastEdits {
		startByte := e.Start + byteDelta
		startRow, startCol := b.Position(startByte)
		removed := b.LastRemoved[i]
		inserted := e.Text
		oldLF := strings.Count(removed, "\n")
		newLF := strings.Count(inserted, "\n")

		switch {
		case removed == "" && startCol == 0 && newLF > 0 && strings.HasSuffix(inserted, "\n"):
			// Pure whole-line insert before startRow: existing startRow moves down intact.
			lt.shiftFrom(startRow, newLF)
		case removed == "" && newLF > 0 && strings.HasPrefix(inserted, "\n") &&
			startByte == b.LineEnd(startRow) &&
			(startByte+len(inserted) == b.Len() || b.ByteAt(startByte+len(inserted)) == '\n'):
			// Pure newline/auto-indent insert at end of startRow: startRow itself is untouched.
			lt.shiftFrom(startRow+1, newLF)
		case inserted == "" && startCol == 0 && oldLF > 0 && strings.HasSuffix(removed, "\n"):
			// Pure whole-line delete of [startRow, startRow+oldLF): following lines shift up intact.
			lt.replaceRange(startRow, startRow+oldLF-1, -oldLF)
		default:
			// General edit touching rows [startRow, startRow+oldLF] inclusive.
			lt.replaceRange(startRow, startRow+oldLF, newLF-oldLF)
		}

		byteDelta += len(inserted) - (e.End - e.Start)
	}
}

// shiftFrom shifts every unchanged row >= splitRow by delta (>0), splitting any
// run straddling splitRow without marking any existing row dirty.
func (lt *LineTracker) shiftFrom(splitRow, delta int) {
	if delta == 0 || len(lt.runs) == 0 {
		return
	}
	out := make([]lineRun, 0, len(lt.runs)+1)
	for _, r := range lt.runs {
		end := r.CurStart + r.Len
		if end <= splitRow {
			out = append(out, r)
			continue
		}
		if r.CurStart < splitRow {
			leftLen := splitRow - r.CurStart
			out = append(out, lineRun{
				CurStart:  r.CurStart,
				OrigStart: r.OrigStart,
				Len:       leftLen,
			})
			out = append(out, lineRun{
				CurStart:  splitRow + delta,
				OrigStart: r.OrigStart + leftLen,
				Len:       r.Len - leftLen,
			})
			continue
		}
		r.CurStart += delta
		out = append(out, r)
	}
	lt.runs = out
}

// replaceRange drops unchanged mappings inside [delStart, delEnd] (inclusive)
// and shifts every unchanged row > delEnd by delta.
func (lt *LineTracker) replaceRange(delStart, delEnd, delta int) {
	if len(lt.runs) == 0 {
		return
	}
	out := make([]lineRun, 0, len(lt.runs)+1)
	for _, r := range lt.runs {
		end := r.CurStart + r.Len // exclusive
		if end <= delStart {
			out = append(out, r)
			continue
		}
		if r.CurStart > delEnd {
			r.CurStart += delta
			out = append(out, r)
			continue
		}
		if r.CurStart < delStart {
			out = append(out, lineRun{
				CurStart:  r.CurStart,
				OrigStart: r.OrigStart,
				Len:       delStart - r.CurStart,
			})
		}
		if end > delEnd+1 {
			skip := (delEnd + 1) - r.CurStart
			out = append(out, lineRun{
				CurStart:  delEnd + 1 + delta,
				OrigStart: r.OrigStart + skip,
				Len:       r.Len - skip,
			})
		}
	}
	lt.runs = out
}
