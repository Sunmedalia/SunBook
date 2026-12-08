package ui

import (
	"context"
	"time"
)

// searchState owns workspace search, find-in-file query, replace invalidation,
// and search sidebar UI state previously flattened onto App.
type searchState struct {
	replaceSeq    int
	cancel        context.CancelFunc
	findQuery     string
	query         string
	cursor        int
	offset        int
	selected      int
	top           int
	inputRect     rect
	results       []searchHit
	running       bool
	errMsg        string
	seq           int
	due           time.Time
	options       searchOptions
	includeCursor int
	includeOffset int
	excludeCursor int
	excludeOffset int
	includeRect   rect
	excludeRect   rect
	pathsVisible  bool
	truncated     bool
	collapsed     map[string]bool
	groupHits     []searchGroupHit
}

func (s *searchState) close() {
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
}

func (s *searchState) stop() {
	s.close()
	s.seq++
	s.running = false
	s.due = zeroTime
}

func (s *searchState) clear() {
	s.stop()
	s.query = ""
	s.cursor = 0
	s.offset = 0
	s.results = nil
	s.selected = 0
	s.top = 0
	s.errMsg = ""
	s.truncated = false
	s.collapsed = nil
}

func (s *searchState) bumpReplaceSeq() {
	s.replaceSeq++
}

func (s *searchState) resetForWorkspaceSwitch() {
	s.bumpReplaceSeq()
	s.clear()
}
