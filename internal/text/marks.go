package text

import "sort"

// Mark represents a range or point anchored in a Buffer that tracks edits
// automatically (similar to Neovim extmarks).
type Mark struct {
	ID                uint64
	Namespace         string
	Start, End        int
	RightGravity      bool
	EndRightGravity   bool
	InvalidateOnTouch bool
	DropCollapsed     bool
	Data              any
}

// MarkSet maintains buffer-anchored marks across edits.
type MarkSet struct {
	nextID uint64
	marks  []Mark
	sorted bool
}

// Add inserts a mark and returns its assigned ID.
func (s *MarkSet) Add(m Mark) uint64 {
	s.nextID++
	m.ID = s.nextID
	if m.End < m.Start {
		m.End = m.Start
	}
	s.marks = append(s.marks, m)
	s.sorted = false
	return m.ID
}

// Delete removes a mark by ID.
func (s *MarkSet) Delete(id uint64) bool {
	for i := range s.marks {
		if s.marks[i].ID == id {
			copy(s.marks[i:], s.marks[i+1:])
			s.marks = s.marks[:len(s.marks)-1]
			return true
		}
	}
	return false
}

// ClearNamespace removes every mark belonging to namespace ns.
func (s *MarkSet) ClearNamespace(ns string) {
	out := s.marks[:0]
	for _, m := range s.marks {
		if m.Namespace != ns {
			out = append(out, m)
		}
	}
	clear(s.marks[len(out):])
	s.marks = out
}

// Len returns the number of live marks.
func (s *MarkSet) Len() int { return len(s.marks) }

func (s *MarkSet) ensureSorted() {
	if s.sorted {
		return
	}
	sort.SliceStable(s.marks, func(i, j int) bool {
		if s.marks[i].Start != s.marks[j].Start {
			return s.marks[i].Start < s.marks[j].Start
		}
		return s.marks[i].End < s.marks[j].End
	})
	s.sorted = true
}

// Query returns marks in namespace ns (or all namespaces if ns == "") overlapping
// [start, end). Point marks (Start == End) match when Start >= start && Start <= end.
func (s *MarkSet) Query(start, end int, ns string) []Mark {
	if len(s.marks) == 0 || end < start {
		return nil
	}
	s.ensureSorted()
	var out []Mark
	for _, m := range s.marks {
		if m.Start > end {
			break
		}
		if ns != "" && m.Namespace != ns {
			continue
		}
		if m.Start == m.End {
			if m.Start >= start && m.Start <= end {
				out = append(out, m)
			}
			continue
		}
		if m.End > start && m.Start < end {
			out = append(out, m)
		}
	}
	return out
}

// ApplyEdits shifts all marks through sorted, non-overlapping edits in one pass.
func (s *MarkSet) ApplyEdits(edits []Edit) {
	if len(edits) == 0 || len(s.marks) == 0 {
		return
	}
	out := s.marks[:0]
	for _, m := range s.marks {
		wasRange := m.End > m.Start
		if m.InvalidateOnTouch && touchesEdits(m.Start, m.End, edits) {
			continue
		}
		m.Start = MapOffsetGravity(m.Start, edits, m.RightGravity)
		m.End = MapOffsetGravity(m.End, edits, m.EndRightGravity)
		if m.End < m.Start {
			m.End = m.Start
		}
		if wasRange && m.DropCollapsed && m.Start == m.End {
			continue
		}
		out = append(out, m)
	}
	clear(s.marks[len(out):])
	s.marks = out
	s.sorted = false
}

func touchesEdits(start, end int, edits []Edit) bool {
	for _, e := range edits {
		if e.Start > end {
			break
		}
		if start == end {
			if e.Start <= start && start <= e.End {
				return true
			}
		} else if e.End > start && e.Start < end {
			return true
		} else if e.Start == e.End && e.Start > start && e.Start < end {
			return true
		}
	}
	return false
}

// MapOffsetGravity maps a byte offset through sorted, non-overlapping edits.
// At an insertion point (e.Start == e.End == p), rightGravity chooses whether
// p moves to the end of the inserted text (true) or stays before it (false).
func MapOffsetGravity(p int, edits []Edit, rightGravity bool) int {
	delta := 0
	for _, e := range edits {
		if p < e.Start {
			break
		}
		if e.Start == e.End && p == e.Start {
			if rightGravity {
				delta += len(e.Text)
			}
			break
		}
		if p <= e.End {
			if p == e.Start && !rightGravity {
				return e.Start + delta
			}
			return e.Start + delta + len(e.Text)
		}
		delta += len(e.Text) - (e.End - e.Start)
	}
	return p + delta
}
