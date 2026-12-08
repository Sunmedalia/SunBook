package editor

import (
	"bytes"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"sunbook/internal/text"
)

var nextViewID atomic.Uint64

var ErrConflict = errors.New("file changed on disk; reload or explicitly overwrite")

// DocSettings holds resolved per-document formatting preferences (e.g. from .editorconfig).
type DocSettings struct {
	TabSize                int
	IndentSize             int
	InsertSpaces           bool
	TrimTrailingWhitespace bool
	InsertFinalNewline     bool
	MaxLineLength          int
	FromEditorConfig       bool
}

type Document struct {
	Buffer         *text.Buffer
	Path           string
	CRLF, BOM      bool
	Settings       DocSettings
	saved          string
	diskHash       [32]byte
	diskState      DiskState
	saveGeneration uint64
	Exists         bool
	dirty          dirtyCache
	store          FileStore
}

// Tabs ask every frame; one comparison per buffer version and save is enough.
type dirtyCache struct {
	buffer         *text.Buffer
	version        int
	saveGeneration uint64
	dirty          bool
}

func New() *Document { return &Document{Buffer: text.New("")} }

func (d *Document) fileStore() FileStore {
	if d.store != nil {
		return d.store
	}
	return LocalFileStore{}
}

// Store returns the FileStore bound to d (nil means LocalFileStore).
func (d *Document) Store() FileStore { return d.store }

// SetStore binds a FileStore (such as a remote SSH workspace store) to d.
func (d *Document) SetStore(store FileStore) { d.store = store }

func Open(path string) (*Document, error) {
	return OpenWith(LocalFileStore{}, path)
}

func OpenWith(store FileStore, path string) (*Document, error) {
	if store == nil {
		store = LocalFileStore{}
	}
	resolved, data, exists, state, err := store.OpenData(path)
	if err != nil {
		return nil, err
	}
	if !exists {
		d := New()
		d.Path = resolved
		d.store = store
		return d, nil
	}
	if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
		return nil, fmt.Errorf("%s is binary or not UTF-8", filepath.Base(resolved))
	}
	d := &Document{
		Path:      resolved,
		Exists:    true,
		diskHash:  state.Hash,
		diskState: state,
		store:     store,
	}
	s, bom, crlf := DecodeText(data)
	d.BOM = bom
	d.CRLF = crlf
	d.Buffer = text.New(s)
	d.saved = s
	return d, nil
}

// DecodeText converts valid UTF-8 file bytes into normalized LF editor text
// while reporting UTF-8 BOM and CRLF metadata without leaking the BOM into the
// buffer text.
func DecodeText(data []byte) (decoded string, bom, crlf bool) {
	bom = bytes.HasPrefix(data, []byte{0xef, 0xbb, 0xbf})
	if bom {
		data = data[3:]
	}
	crlf = bytes.Contains(data, []byte("\r\n"))
	return strings.ReplaceAll(string(data), "\r\n", "\n"), bom, crlf
}
func (d *Document) Dirty() bool {
	c := d.dirty
	if c.buffer != d.Buffer || c.version != d.Buffer.Version || c.saveGeneration != d.saveGeneration {
		c = dirtyCache{d.Buffer, d.Buffer.Version, d.saveGeneration, !d.Buffer.Equal(d.saved)}
		d.dirty = c
	}
	return c.dirty
}
func (d *Document) Name() string {
	if d.Path == "" {
		return "Untitled"
	}
	return filepath.Base(d.Path)
}
func (d *Document) DiskChanged() bool {
	if d.Path == "" {
		return false
	}
	state, err := d.fileStore().InspectDisk(d.Path, DiskState{}, true)
	if err != nil {
		return d.Exists
	}
	return !d.Exists || state.Hash != d.diskHash
}
func (d *Document) Save(force bool) error {
	if d.Buffer == nil {
		return d.SaveText("", force)
	}
	return d.SaveText(d.Buffer.String(), force)
}

// SaveText writes s to d.Path using d's line-ending and BOM settings without
// mutating d.Buffer on failure. On success it updates d's saved snapshot, disk
// hash/state, and undo boundary.
func (d *Document) SaveText(s string, force bool) error {
	if d.Path == "" {
		return errors.New("choose a path with Save As")
	}
	out := s
	if d.CRLF {
		out = strings.ReplaceAll(s, "\n", "\r\n")
	}
	if d.BOM {
		out = "\ufeff" + out
	}
	state, err := d.fileStore().SaveData(d.Path, []byte(out), d.diskHash, d.Exists, force)
	if err != nil {
		return err
	}
	d.saved = s
	d.diskHash = state.Hash
	d.Exists = true
	d.saveGeneration++
	d.diskState = state
	if d.Buffer != nil {
		d.Buffer.BreakUndoGroup()
	}
	return nil
}

// SyncCleanDiskState updates d's saved text and disk metadata after an external
// synchronized write (such as ACP fs/write_text_file applied onto a clean open
// buffer) so d stays clean and file polling does not report a spurious conflict
// while preserving the buffer's Undo history.
func (d *Document) SyncCleanDiskState(savedText string, state DiskState, exists bool) {
	if d == nil {
		return
	}
	d.saved = savedText
	d.diskHash = state.Hash
	d.diskState = state
	d.Exists = exists
	d.saveGeneration++
	if d.Buffer != nil {
		d.Buffer.BreakUndoGroup()
	}
}

// UpdateDiskState refreshes d's observed on-disk hash/metadata without clearing
// d.Dirty() when d already carries unsaved user edits.
func (d *Document) UpdateDiskState(state DiskState, exists bool) {
	if d == nil {
		return
	}
	d.diskHash = state.Hash
	d.diskState = state
	d.Exists = exists
}

type View struct {
	ID         uint64
	Doc        *Document
	Selections []text.Selection
	Top, Left  int
	TopSubRow  int
	Preferred  int
	Folds      FoldSet
}

func NewView(d *Document) *View {
	id := nextViewID.Add(1)
	v := &View{ID: id, Doc: d, Selections: []text.Selection{{}}, Preferred: -1}
	if d != nil && d.Buffer != nil {
		v.Folds.Bind(d.Buffer, id)
	}
	return v
}

// Close releases per-view buffer marks (such as fold anchors).
func (v *View) Close() {
	if v == nil {
		return
	}
	v.Folds.Release()
}
func (v *View) Head() int {
	if len(v.Selections) == 0 {
		v.Selections = []text.Selection{{}}
	}
	return v.Selections[len(v.Selections)-1].Head
}
func (v *View) Set(p int, selecting bool) {
	p = v.Doc.Buffer.Snap(p)
	if !selecting {
		v.Selections = []text.Selection{{Anchor: p, Head: p}}
	} else {
		v.Selections[len(v.Selections)-1].Head = p
	}
	v.Preferred = -1
	v.Doc.Buffer.BreakUndoGroup()
}
func (v *View) Insert(s string) bool {
	return v.ReplaceRanges(v.Selections, s)
}

// InsertCoalesced inserts s and allows contiguous typing to coalesce into the
// active undo step.
func (v *View) InsertCoalesced(s string, now time.Time) bool {
	return v.ReplaceRangesWith(v.Selections, s, text.ApplyOptions{
		Coalesce: text.CoalesceInsert,
		Now:      now,
	})
}

// ReplaceRanges preserves the original selections for undo, even when a cut
// or backspace has expanded the affected ranges beyond the original carets.
func (v *View) ReplaceRanges(ranges []text.Selection, s string) bool {
	return v.ReplaceRangesWith(ranges, s, text.ApplyOptions{})
}

// ReplaceRangesWith is like ReplaceRanges but applies opts for undo coalescing.
func (v *View) ReplaceRangesWith(ranges []text.Selection, s string, opts text.ApplyOptions) bool {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	ranges = text.NormalizeSelections(ranges)
	var edits []text.Edit
	var after []text.Selection
	delta := 0
	for _, sel := range ranges {
		lo, hi := sel.Range()
		if lo != hi || s != "" {
			edits = append(edits, text.Edit{Start: lo, End: hi, Text: s})
		}
		p := lo + delta + len(s)
		after = append(after, text.Selection{Anchor: p, Head: p})
		delta += len(s) - (hi - lo)
	}
	after = text.NormalizeSelections(after)
	if v.Doc.Buffer.ApplyWith(edits, v.Selections, after, opts) {
		v.Selections = after
		v.Preferred = -1
		return true
	}
	return false
}
func (v *View) Delete(back, word bool) bool {
	return v.deleteWith(back, word, text.ApplyOptions{})
}

// DeleteCoalesced deletes character/word ranges and coalesces single-grapheme
// contiguous backspace/delete steps into one undo transaction.
func (v *View) DeleteCoalesced(back, word bool, now time.Time) bool {
	if word {
		return v.deleteWith(back, true, text.ApplyOptions{})
	}
	kind := text.CoalesceDelete
	if back {
		kind = text.CoalesceBackspace
	}
	return v.deleteWith(back, false, text.ApplyOptions{Coalesce: kind, Now: now})
}

func (v *View) deleteWith(back, word bool, opts text.ApplyOptions) bool {
	b := v.Doc.Buffer
	ranges := append([]text.Selection(nil), v.Selections...)
	for i, sel := range ranges {
		if !sel.Empty() {
			// Deleting an active selection should not coalesce with plain char deletes.
			opts.Coalesce = text.CoalesceNone
			continue
		}
		p := sel.Head
		q := p
		if word {
			dir := 1
			if back {
				dir = -1
			}
			q = b.WordMove(p, dir)
		} else if back {
			q = b.Prev(p)
			if q+1 == p && p < b.Len() {
				pairs := map[byte]byte{'(': ')', '[': ']', '{': '}', 34: 34, 39: 39}
				if close, ok := pairs[b.ByteAt(q)]; ok && b.ByteAt(p) == close {
					ranges[i] = text.Selection{Anchor: q, Head: p + 1}
					opts.Coalesce = text.CoalesceNone
					continue
				}
			}
		} else {
			q = b.Next(p)
		}
		ranges[i] = text.Selection{Anchor: p, Head: q}
	}
	return v.ReplaceRangesWith(ranges, "", opts)
}
func (v *View) Move(dx, dy int, selecting, word bool, tab int) {
	b := v.Doc.Buffer
	for i, sel := range v.Selections {
		p := sel.Head
		if !selecting && !sel.Empty() && dy == 0 && !word {
			lo, hi := sel.Range()
			if dx < 0 {
				p = lo
			} else {
				p = hi
			}
		} else if dy != 0 {
			r, c := b.Position(p)
			goal := v.Preferred
			if goal < 0 {
				goal = text.Column(b.Line(r), c, tab)
			}
			if len(v.Folds.Folds) > 0 {
				steps := dy
				dir := 1
				if steps < 0 {
					steps, dir = -steps, -1
				}
				for range steps {
					next := r + dir
					if next < 0 {
						r = 0
						break
					}
					if next >= b.LineCount() {
						r = b.LineCount() - 1
						break
					}
					if dir > 0 {
						r = v.Folds.NextVisibleLine(next, b.LineCount())
					} else {
						r = v.Folds.PrevVisibleLine(next)
					}
				}
			} else {
				r = max(0, min(r+dy, b.LineCount()-1))
			}
			p = b.LineStart(r) + text.Offset(b.Line(r), goal, tab)
			if len(v.Selections) == 1 {
				v.Preferred = goal
			}
		} else if word {
			p = b.WordMove(p, dx)
		} else if dx < 0 {
			p = b.Prev(p)
		} else {
			p = b.Next(p)
		}
		if selecting {
			v.Selections[i].Head = p
		} else {
			v.Selections[i] = text.Selection{Anchor: p, Head: p}
		}
	}
	if dy == 0 {
		v.Preferred = -1
	}
	v.Doc.Buffer.BreakUndoGroup()
}
func (v *View) Undo(redo bool) bool {
	var s []text.Selection
	var ok bool
	if redo {
		s, ok = v.Doc.Buffer.Redo()
	} else {
		s, ok = v.Doc.Buffer.Undo()
	}
	if ok {
		v.Selections = s
		v.Preferred = -1
	}
	return ok
}
func (v *View) SelectNext() bool {
	s := v.Doc.Buffer.String()
	sel := v.Selections[len(v.Selections)-1]
	lo, hi := sel.Range()
	if lo == hi {
		lo, hi = text.WordRange(s, lo)
		v.Selections[len(v.Selections)-1] = text.Selection{Anchor: lo, Head: hi}
		return hi > lo
	}
	needle := s[lo:hi]
	at := strings.Index(s[hi:], needle)
	if at >= 0 {
		at += hi
	} else {
		at = strings.Index(s[:lo], needle)
	}
	if at < 0 {
		return false
	}
	for _, v := range v.Selections {
		a, z := v.Range()
		if at < z && at+len(needle) > a {
			return false
		}
	}
	v.Selections = append(v.Selections, text.Selection{Anchor: at, Head: at + len(needle)})
	v.Doc.Buffer.BreakUndoGroup()
	return true
}
func (v *View) SelectedText() string {
	var parts []string
	b := v.Doc.Buffer
	for _, sel := range v.Selections {
		a, z := sel.Range()
		if a == z {
			row, _ := b.Position(a)
			a = b.LineStart(row)
			z = b.LineEnd(row)
			if z < b.Len() {
				z++
			}
		}
		parts = append(parts, b.Slice(a, z))
	}
	return strings.Join(parts, "\n")
}

// MoveDisplay moves selections vertically through display rows when soft-wrap
// or inline virtual text is active, preserving preferred visual column.
func (v *View) MoveDisplay(dy int, selecting bool, cfg DisplayConfig) {
	b := v.Doc.Buffer
	for i, sel := range v.Selections {
		goal := v.Preferred
		p, newGoal := MoveDisplayVertical(b, sel.Head, dy, goal, cfg)
		if len(v.Selections) == 1 {
			v.Preferred = newGoal
		}
		if selecting {
			v.Selections[i].Head = p
		} else {
			v.Selections[i] = text.Selection{Anchor: p, Head: p}
		}
	}
	v.Doc.Buffer.BreakUndoGroup()
}

// Clamp snaps a view's selections to grapheme boundaries after an edit.
func (v *View) Clamp() {
	b := v.Doc.Buffer
	for i, s := range v.Selections {
		v.Selections[i] = text.Selection{Anchor: b.Snap(s.Anchor), Head: b.Snap(s.Head)}
	}
	v.Folds.Sync(b)
	v.Top = max(0, min(v.Top, v.Doc.Buffer.LineCount()-1))
	if v.TopSubRow < 0 {
		v.TopSubRow = 0
	}
}
