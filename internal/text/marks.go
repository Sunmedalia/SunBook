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

type nsMarkBucket struct {
	marks   []Mark
	sorted  bool
	maxSpan int
}

func (b *nsMarkBucket) ensureSorted() {
	if b.sorted {
		return
	}
	sort.SliceStable(b.marks, func(i, j int) bool {
		if b.marks[i].Start != b.marks[j].Start {
			return b.marks[i].Start < b.marks[j].Start
		}
		return b.marks[i].End < b.marks[j].End
	})
	maxSpan := 0
	for _, m := range b.marks {
		if span := m.End - m.Start; span > maxSpan {
			maxSpan = span
		}
	}
	b.maxSpan = maxSpan
	b.sorted = true
}

func (b *nsMarkBucket) query(start, end int, out []Mark) []Mark {
	if len(b.marks) == 0 || end < start {
		return out
	}
	b.ensureSorted()
	lo := 0
	if minStart := start - b.maxSpan; minStart > 0 {
		lo = sort.Search(len(b.marks), func(i int) bool {
			return b.marks[i].Start >= minStart
		})
	}
	for i := lo; i < len(b.marks); i++ {
		m := b.marks[i]
		if m.Start > end {
			break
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

// MarkSet maintains buffer-anchored marks across edits, partitioned by
// namespace for O(log M + K) viewport range queries.
type MarkSet struct {
	nextID uint64
	byNS   map[string]*nsMarkBucket
	idNS   map[uint64]string
	count  int
}

func (s *MarkSet) bucket(ns string) *nsMarkBucket {
	if s.byNS == nil {
		s.byNS = make(map[string]*nsMarkBucket)
		s.idNS = make(map[uint64]string)
	}
	b := s.byNS[ns]
	if b == nil {
		b = &nsMarkBucket{sorted: true}
		s.byNS[ns] = b
	}
	return b
}

// Add inserts a mark and returns its assigned ID.
func (s *MarkSet) Add(m Mark) uint64 {
	s.nextID++
	m.ID = s.nextID
	if m.End < m.Start {
		m.End = m.Start
	}
	b := s.bucket(m.Namespace)
	if n := len(b.marks); n > 0 && b.sorted {
		prev := b.marks[n-1]
		if m.Start < prev.Start || (m.Start == prev.Start && m.End < prev.End) {
			b.sorted = false
		}
	}
	b.marks = append(b.marks, m)
	if span := m.End - m.Start; span > b.maxSpan {
		b.maxSpan = span
	}
	s.idNS[m.ID] = m.Namespace
	s.count++
	return m.ID
}

// Get retrieves a live mark by ID.
func (s *MarkSet) Get(id uint64) (Mark, bool) {
	if s == nil || id == 0 || len(s.idNS) == 0 {
		return Mark{}, false
	}
	ns, ok := s.idNS[id]
	if !ok {
		return Mark{}, false
	}
	b := s.byNS[ns]
	if b == nil {
		return Mark{}, false
	}
	for _, m := range b.marks {
		if m.ID == id {
			return m, true
		}
	}
	return Mark{}, false
}

// SetGravity updates the left/right anchoring gravities of a live mark in place
// without changing its ID or current byte span.
func (s *MarkSet) SetGravity(id uint64, rightGravity, endRightGravity bool) bool {
	if s == nil || id == 0 || len(s.idNS) == 0 {
		return false
	}
	ns, ok := s.idNS[id]
	if !ok {
		return false
	}
	b := s.byNS[ns]
	if b == nil {
		return false
	}
	for i := range b.marks {
		if b.marks[i].ID == id {
			b.marks[i].RightGravity = rightGravity
			b.marks[i].EndRightGravity = endRightGravity
			return true
		}
	}
	return false
}

// SetSpan updates the byte span [start, end] of a live mark in place without
// changing its ID or gravities.
func (s *MarkSet) SetSpan(id uint64, start, end int) bool {
	if s == nil || id == 0 || len(s.idNS) == 0 {
		return false
	}
	if start < 0 {
		start = 0
	}
	if end < start {
		end = start
	}
	ns, ok := s.idNS[id]
	if !ok {
		return false
	}
	b := s.byNS[ns]
	if b == nil {
		return false
	}
	for i := range b.marks {
		if b.marks[i].ID == id {
			b.marks[i].Start = start
			b.marks[i].End = end
			if span := end - start; span > b.maxSpan {
				b.maxSpan = span
			}
			b.sorted = false
			return true
		}
	}
	return false
}

// Delete removes a mark by ID.
func (s *MarkSet) Delete(id uint64) bool {
	if s == nil || id == 0 || len(s.idNS) == 0 {
		return false
	}
	ns, ok := s.idNS[id]
	if !ok {
		return false
	}
	b := s.byNS[ns]
	if b == nil {
		delete(s.idNS, id)
		return false
	}
	for i := range b.marks {
		if b.marks[i].ID == id {
			copy(b.marks[i:], b.marks[i+1:])
			b.marks[len(b.marks)-1] = Mark{}
			b.marks = b.marks[:len(b.marks)-1]
			delete(s.idNS, id)
			s.count--
			return true
		}
	}
	delete(s.idNS, id)
	return false
}

// ClearNamespace removes every mark belonging to namespace ns.
func (s *MarkSet) ClearNamespace(ns string) {
	if s == nil || len(s.byNS) == 0 {
		return
	}
	b := s.byNS[ns]
	if b == nil || len(b.marks) == 0 {
		return
	}
	for _, m := range b.marks {
		delete(s.idNS, m.ID)
	}
	s.count -= len(b.marks)
	clear(b.marks)
	b.marks = b.marks[:0]
	b.maxSpan = 0
	b.sorted = true
}

// ReplaceNamespace replaces all marks in namespace ns with marks in one pass.
// Every inserted mark has its Namespace forced to ns and receives a fresh ID.
func (s *MarkSet) ReplaceNamespace(ns string, marks []Mark) {
	if s == nil {
		return
	}
	s.ClearNamespace(ns)
	if len(marks) == 0 {
		return
	}
	b := s.bucket(ns)
	if cap(b.marks) < len(marks) {
		b.marks = make([]Mark, 0, len(marks))
	}
	sorted := true
	maxSpan := 0
	for i, m := range marks {
		s.nextID++
		m.ID = s.nextID
		m.Namespace = ns
		if m.End < m.Start {
			m.End = m.Start
		}
		if i > 0 && sorted {
			prev := b.marks[i-1]
			if m.Start < prev.Start || (m.Start == prev.Start && m.End < prev.End) {
				sorted = false
			}
		}
		if span := m.End - m.Start; span > maxSpan {
			maxSpan = span
		}
		b.marks = append(b.marks, m)
		s.idNS[m.ID] = ns
	}
	b.sorted = sorted
	b.maxSpan = maxSpan
	s.count += len(marks)
}

// All returns a sorted copy of all live marks in namespace ns (or across all
// namespaces if ns == "").
func (s *MarkSet) All(ns string) []Mark {
	if s == nil || s.count == 0 {
		return nil
	}
	if ns != "" {
		b := s.byNS[ns]
		if b == nil || len(b.marks) == 0 {
			return nil
		}
		b.ensureSorted()
		out := make([]Mark, len(b.marks))
		copy(out, b.marks)
		return out
	}
	out := make([]Mark, 0, s.count)
	for _, b := range s.byNS {
		out = append(out, b.marks...)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Start != out[j].Start {
			return out[i].Start < out[j].Start
		}
		if out[i].End != out[j].End {
			return out[i].End < out[j].End
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// HasMarks reports whether the set contains at least one live mark.
func (s *MarkSet) HasMarks() bool { return s != nil && s.count > 0 }

// Len returns the number of live marks.
func (s *MarkSet) Len() int {
	if s == nil {
		return 0
	}
	return s.count
}

// Query returns marks in namespace ns (or all namespaces if ns == "") overlapping
// [start, end). Point marks (Start == End) match when Start >= start && Start <= end.
func (s *MarkSet) Query(start, end int, ns string) []Mark {
	if s == nil || s.count == 0 || end < start {
		return nil
	}
	if ns != "" {
		b := s.byNS[ns]
		if b == nil {
			return nil
		}
		return b.query(start, end, nil)
	}
	var out []Mark
	for _, b := range s.byNS {
		out = b.query(start, end, out)
	}
	if len(out) > 1 {
		sort.SliceStable(out, func(i, j int) bool {
			if out[i].Start != out[j].Start {
				return out[i].Start < out[j].Start
			}
			if out[i].End != out[j].End {
				return out[i].End < out[j].End
			}
			return out[i].ID < out[j].ID
		})
	}
	return out
}

// ApplyEdits shifts all marks through sorted, non-overlapping edits in one pass.
func (s *MarkSet) ApplyEdits(edits []Edit) {
	if s == nil || len(edits) == 0 || s.count == 0 {
		return
	}
	for _, b := range s.byNS {
		if len(b.marks) == 0 {
			continue
		}
		out := b.marks[:0]
		maxSpan := 0
		for _, m := range b.marks {
			wasRange := m.End > m.Start
			if m.InvalidateOnTouch && touchesEdits(m.Start, m.End, edits) {
				delete(s.idNS, m.ID)
				s.count--
				continue
			}
			m.Start = MapOffsetGravity(m.Start, edits, m.RightGravity)
			m.End = MapOffsetGravity(m.End, edits, m.EndRightGravity)
			if m.End < m.Start {
				m.End = m.Start
			}
			if wasRange && m.DropCollapsed && m.Start == m.End {
				delete(s.idNS, m.ID)
				s.count--
				continue
			}
			if span := m.End - m.Start; span > maxSpan {
				maxSpan = span
			}
			out = append(out, m)
		}
		clear(b.marks[len(out):])
		b.marks = out
		b.maxSpan = maxSpan
		b.sorted = false
	}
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
