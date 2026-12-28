package ui

import (
	"container/heap"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/text"
)

type openEntry struct {
	Name, Path string
	Dir        bool
}
type openPicker struct {
	baseModalContent
	Quick                                bool
	FolderOnly                           bool
	Dir, ReadDir, Error                  string
	Index                                fileIndex
	Entries                              []openEntry
	Loading                              bool
	Seq                                  int
	Path                                 string
	PathCursor, PathOffset               int
	EditingPath, SelectPath              bool
	PathRect, UpRect, GoRect, FolderRect rect
	Preview                              *pickerPreview

	lastIndexPtr  *string
	lastIndexLen  int
	lastNormQuery string
	lastMatches   []int
}

func (s *openPicker) ResetFrameGeometry() {
	s.UpRect = rect{}
	s.GoRect = rect{}
	s.PathRect = rect{}
	s.FolderRect = rect{}
	if s.Preview != nil {
		s.Preview.ResetFrameGeometry()
	}
}

func (s *openPicker) Layout(a *App, m *modal, w, h int) modalLayout {
	if s.Preview != nil {
		return s.Preview.Layout(a, m, w, h)
	}
	return modalLayout{}
}

func (s *openPicker) SubtitleOverride(_ *App, m *modal) (string, bool, bool, bool) {
	if !s.Quick {
		return "", false, true, true
	}
	subtitle := m.Subtitle
	if m.Selected >= 0 && m.Selected < len(m.Visible) {
		subtitle = m.Visible[m.Selected].Path
	}
	return subtitle, true, m.Compact, true
}

func (s *openPicker) InputFocused() bool { return !s.EditingPath }

func (s *openPicker) RenderHeader(a *App, m *modal, box rect, contentY, leftTextW int, _ tcell.Style) int {
	if !s.Quick {
		a.drawOpenNavigation(m, rect{box.X + 2, box.Y + 1, leftTextW, 1})
	}
	return contentY
}

func (s *openPicker) SelectionStyle(a *App, _ *modal, row rect) (tcell.Style, bool) {
	return a.drawFileSelection(row, !s.EditingPath), true
}

func (s *openPicker) RenderRowPrefix(a *App, _ *modal, it item, x, y, maxW int, style tcell.Style) int {
	return a.drawFileIcon(x, y, maxW, it.Path, it.Dir, false, style)
}

func (s *openPicker) EmptyText(m *modal) (string, bool) {
	if m.Empty != "" {
		return m.Empty, true
	}
	return "No matches", true
}

func (s *openPicker) RenderRightPane(a *App, m *modal, area rect) {
	if s.Preview != nil {
		s.Preview.RenderRightPane(a, m, area)
	}
}

func (s *openPicker) HandleKey(a *App, m *modal, e *tcell.EventKey, name string) bool {
	if a.openPathKey(m, e, name) {
		return true
	}
	if name == "alt+up" {
		a.openParent(m)
		return true
	}
	return false
}

func (s *openPicker) HandleMouse(a *App, m *modal, x, y int, fresh bool, wheel int) bool {
	if a.openNavigationMouse(m, x, y, fresh) {
		return true
	}
	if s.Preview != nil && s.Preview.HandleMouse(a, m, x, y, fresh, wheel) {
		return true
	}
	return false
}

func (s *openPicker) FilterItems(a *App, m *modal) bool {
	a.updateOpenModal(m)
	return true
}

func (s *openPicker) InsertText(a *App, m *modal, text string) bool {
	if s.EditingPath {
		a.insertOpenPath(m, text)
		return true
	}
	return false
}

func (s *openPicker) OnListClick(_ *App, _ *modal, _ int) {
	s.EditingPath = false
	s.SelectPath = false
}

func (s *openPicker) OnSelectionChanged(a *App, m *modal, changed bool) {
	if s.Preview != nil {
		s.Preview.OnSelectionChanged(a, m, changed)
	}
}

func (s *openPicker) ScrollSecondary(a *App, m *modal, delta int) bool {
	if s.Preview != nil {
		return s.Preview.ScrollSecondary(a, m, delta)
	}
	return false
}

func (a *App) quickOpen() {
	m := a.openBrowserModal(true, false)
	s := m.openPicker()
	if a.treeIndexReady {
		s.Index = a.treeFiles
		a.updateOpenModal(m)
	} else {
		s.Loading = true
		a.updateOpenModal(m)
		a.loadTreeIndex()
	}
}
func (a *App) fileOpen()   { a.openBrowserModal(false, false) }
func (a *App) openFolder() { a.openBrowserModal(false, true) }
func (a *App) openModal(quick bool) *modal {
	return a.openBrowserModal(quick, false)
}
func (a *App) openBrowserModal(quick, folderOnly bool) *modal {
	title := "Open File / Folder"
	placeholder := "File or folder name, or path…"
	hint := a.openModalHint(quick, folderOnly)
	if quick {
		title = "Quick Open"
		placeholder = "File name or path…"
	} else if folderOnly {
		title = "Open Folder"
		placeholder = "Folder name or path…"
	}
	picker := &openPicker{
		baseModalContent: baseModalContent{kind: modalKindOpenPicker},
		Quick:            quick,
		FolderOnly:       folderOnly,
		Dir:              a.root,
		Path:             a.root,
		PathCursor:       len(a.root),
	}
	if quick {
		picker.Preview = newPickerPreview()
	}
	m := &modal{Title: title, InputEnabled: true, Hint: hint, Placeholder: placeholder, Content: picker}
	m.Accept = func(split bool) { a.acceptOpen(m, split) }
	m.Complete = func() { a.completeOpen(m) }
	a.setModal(m)
	return m
}
func (a *App) openModalHint(quick, folderOnly bool) string {
	if quick {
		return "Type filename · :line:column jumps · Ctrl+Enter opens in split"
	}
	if folderOnly {
		return "Enter opens folder · Tab browses inside · Ctrl+L path · Alt+↑ up · Esc closes"
	}
	return "Ctrl+L path · Tab complete · Alt+↑ up · Ctrl+Enter open folder/split · Alt+Enter open folder · Esc closes"
}
func splitOpenLocation(s string) (string, int, int) {
	parts := strings.Split(s, ":")
	if len(parts) < 2 {
		return s, 0, 0
	}
	last, e := strconv.Atoi(parts[len(parts)-1])
	if e != nil || last < 1 {
		return s, 0, 0
	}
	if len(parts) >= 3 {
		if line, e := strconv.Atoi(parts[len(parts)-2]); e == nil && line > 0 {
			return strings.Join(parts[:len(parts)-2], ":"), line, last
		}
	}
	return strings.Join(parts[:len(parts)-1], ":"), last, 1
}
func openPath(base, path string) string {
	if rest, ok := splitHomePrefix(path); ok {
		if home, e := os.UserHomeDir(); e == nil {
			path = filepath.Join(home, rest)
		}
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(base, path)
	}
	return filepath.Clean(path)
}

func (a *App) resolveOpenPath(base, path string) string {
	if rest, ok := a.splitHomePrefix(path); ok {
		if home, e := a.workspace().HomeDir(a.ctx); e == nil && home != "" {
			path = a.pathJoin(home, rest)
		}
	}
	if !a.pathIsAbs(path) {
		path = a.pathJoin(base, path)
	}
	return a.pathClean(path)
}
func fileRank(path, query string) (int, bool) {
	path = strings.ToLower(filepath.ToSlash(path))
	return newFileRanker(query).rank(path, filepath.Base(path))
}

// fileRanker prepares a query once so ranking many paths repeats no work.
type fileRanker struct {
	words     []string
	wordASCII []bool
	needle    [][]rune
}

func newFileRanker(query string) fileRanker {
	var f fileRanker
	f.words = strings.Fields(strings.ToLower(strings.TrimSpace(query)))
	f.wordASCII = make([]bool, len(f.words))
	f.needle = make([][]rune, len(f.words))
	for i, word := range f.words {
		f.wordASCII[i] = isASCII(word)
		if !f.wordASCII[i] {
			f.needle[i] = []rune(word)
		}
	}
	return f
}

func isSepByte(b byte) bool {
	return b == '/' || b == '_' || b == '-' || b == '.' || b == ' '
}

func isSepRune(r rune) bool {
	return r == '/' || r == '_' || r == '-' || r == '.' || r == ' '
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// fzfScoreASCII finds the tightest window matching needle in hay (both lower-case ASCII)
// using an fzf-style forward scan followed by a backward contraction, then scores
// consecutive runs and separator boundaries without heap allocations.
func fzfScoreASCII(hay, needle string) (int, bool) {
	n := len(needle)
	if n == 0 {
		return 0, true
	}
	// Forward pass: find earliest end position where all needle bytes appear.
	j := 0
	end := -1
	for i := 0; i < len(hay); i++ {
		if hay[i] == needle[j] {
			j++
			if j == n {
				end = i
				break
			}
		}
	}
	if end < 0 {
		return 0, false
	}
	// Backward pass from end to tighten the matching window and prefer later boundaries.
	j = n - 1
	start := end
	for i := end; i >= 0; i-- {
		if hay[i] == needle[j] {
			start = i
			j--
			if j < 0 {
				break
			}
		}
	}
	// Score inside [start, end] left-to-right.
	score := 0
	j = 0
	prev := -2
	consec := 0
	for i := start; i <= end && j < n; i++ {
		if hay[i] == needle[j] {
			score += 20
			if i == prev+1 {
				consec++
				score += 30 + consec*5
			} else {
				consec = 0
				if prev >= 0 {
					score -= min(15, i-prev-1)
				}
			}
			if i == 0 || isSepByte(hay[i-1]) {
				score += 35
			}
			prev = i
			j++
		}
	}
	return score - len(hay)/4 - (end - start), true
}

func fzfScoreRunes(hay string, needle []rune) (int, bool) {
	n := len(needle)
	if n == 0 {
		return 0, true
	}
	j, previous := 0, -2
	score := 0
	i, before := 0, rune(0)
	for _, r := range hay {
		if j < n && r == needle[j] {
			score += 20
			if i == previous+1 {
				score += 35
			}
			if i == 0 || isSepRune(before) {
				score += 35
			}
			previous = i
			j++
		}
		before = r
		i++
	}
	if j != n {
		return 0, false
	}
	return score - i, true
}

// fuzzyMatchPositions returns sorted byte offsets in label that match query words
// (used only for visible modal rows to highlight matched characters).
func fuzzyMatchPositions(label, query string) []int {
	words := strings.Fields(strings.ToLower(strings.TrimSpace(query)))
	if len(words) == 0 || label == "" {
		return nil
	}
	lower := strings.ToLower(label)
	var offs []int
	var lowerRunes []rune
	var origBytes []int
	for idx, r := range label {
		origBytes = append(origBytes, idx)
		// Map rune to lowercase rune (keeping 1:1 alignment with origBytes).
		lr := r
		if r >= 'A' && r <= 'Z' {
			lr = r + ('a' - 'A')
		} else if r >= 0x80 {
			for _, cr := range strings.ToLower(string(r)) {
				lr = cr
				break
			}
		}
		lowerRunes = append(lowerRunes, lr)
	}
	seen := make([]bool, len(origBytes))
	for _, w := range words {
		needle := []rune(w)
		if len(needle) == 0 {
			continue
		}
		// Prefer exact contiguous substring match first.
		if subIdx := strings.Index(lower, w); subIdx >= 0 && len(lower) == len(label) {
			for k := range origBytes {
				if origBytes[k] >= subIdx && origBytes[k] < subIdx+len(w) {
					seen[k] = true
				}
			}
			continue
		}
		// Forward + backward tightest subsequence window on lowerRunes.
		j := 0
		end := -1
		for i, r := range lowerRunes {
			if r == needle[j] {
				j++
				if j == len(needle) {
					end = i
					break
				}
			}
		}
		if end < 0 {
			continue
		}
		j = len(needle) - 1
		for i := end; i >= 0; i-- {
			if lowerRunes[i] == needle[j] {
				seen[i] = true
				j--
				if j < 0 {
					break
				}
			}
		}
	}
	for i, hit := range seen {
		if hit {
			offs = append(offs, origBytes[i])
		}
	}
	return offs
}

// rank scores a lower-case, slash-separated path and its filepath.Base.
func (f fileRanker) rank(path, base string) (int, bool) {
	if len(f.words) == 0 {
		return 0, true
	}
	score := 0
	for w, word := range f.words {
		if f.wordASCII[w] {
			// Single-pass subsequence precheck rejects non-matching paths before
			// running base/path substring and fzf-window scoring.
			if !fuzzyLowerASCII(path, word) {
				return 0, false
			}
		}
		if base == word {
			score += 10000
			continue
		}
		if strings.HasPrefix(base, word) {
			score += 8000 - min(500, len(base))
			continue
		}
		if idx := strings.Index(base, word); idx >= 0 {
			bonus := 0
			if idx > 0 && isSepByte(base[idx-1]) {
				bonus = 250
			}
			score += 6000 + bonus - min(500, len(base))
			continue
		}
		if idx := strings.Index(path, word); idx >= 0 {
			bonus := 0
			if idx == 0 || isSepByte(path[idx-1]) {
				bonus = 250
			}
			score += 4000 + bonus - min(500, len(path))
			continue
		}
		if f.wordASCII[w] && isASCII(path) {
			if part, ok := fzfScoreASCII(base, word); ok {
				score += 2500 + part
				continue
			}
			if part, ok := fzfScoreASCII(path, word); ok {
				score += 1000 + part
				continue
			}
			return 0, false
		}
		needle := f.needle[w]
		if needle == nil {
			needle = []rune(word)
		}
		if part, ok := fzfScoreRunes(base, needle); ok {
			score += 2500 + part
			continue
		}
		if part, ok := fzfScoreRunes(path, needle); ok {
			score += 1000 + part
			continue
		}
		return 0, false
	}
	return score, true
}

type rankedFile struct {
	path, rel string
	score     int
}

// rankedFiles keeps the best files, highest score first and then by path.
// Paths are unique, so this order is total and the kept set is exact.
type rankedFiles []rankedFile

func rankedBefore(x, y rankedFile) bool {
	if x.score != y.score {
		return x.score > y.score
	}
	return x.path < y.path
}
func (h rankedFiles) Len() int           { return len(h) }
func (h rankedFiles) Less(i, j int) bool { return rankedBefore(h[j], h[i]) } // worst on top
func (h rankedFiles) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *rankedFiles) Push(x any)        { *h = append(*h, x.(rankedFile)) }
func (h *rankedFiles) Pop() any {
	old := *h
	x := old[len(old)-1]
	*h = old[:len(old)-1]
	return x
}
func (h *rankedFiles) offer(f rankedFile, limit int) {
	if h.Len() < limit {
		heap.Push(h, f)
	} else if rankedBefore(f, (*h)[0]) {
		(*h)[0] = f
		heap.Fix(h, 0)
	}
}
func (h rankedFiles) sorted() []rankedFile {
	out := append([]rankedFile(nil), h...)
	sort.Slice(out, func(i, j int) bool { return rankedBefore(out[i], out[j]) })
	return out
}

func (a *App) updateOpenModal(m *modal) {
	if a.modal != m || m.openPicker() == nil {
		return
	}
	s := m.openPicker()
	query, _, _ := splitOpenLocation(strings.TrimSpace(m.Input))
	if s.Quick {
		m.Subtitle = "Recent files and workspace · " + a.root
		// Recent and open files come first; the index supplies precomputed
		// relative and lower-case paths for everything else.
		var extra []string
		extra = append(extra, a.recentFiles...)
		for _, d := range a.docs {
			if d.Path != "" {
				extra = append(extra, d.Path)
			}
		}
		index := s.Index
		if query != m.Input {
			exact := func(path, rel, name string) bool {
				return m.Input == rel || m.Input == name || m.Input == path
			}
			matched := false
			for _, path := range extra {
				rel, _ := a.pathRel(a.root, path)
				if exact(path, rel, a.pathBase(path)) {
					matched = true
					break
				}
			}
			for i := 0; !matched && i < len(index.Paths); i++ {
				matched = exact(index.Paths[i], index.Rel[i], index.Names[i])
			}
			if matched {
				query = m.Input
			}
		}
		recent := make(map[string]int, len(a.recentFiles))
		for i, path := range a.recentFiles {
			if _, ok := recent[path]; !ok {
				recent[path] = i
			}
		}
		ranker := newFileRanker(query)
		top := &rankedFiles{}
		seen := make(map[string]bool, len(extra))
		consider := func(path, rel, key, base string) bool {
			score, ok := ranker.rank(key, base)
			if !ok {
				return false
			}
			if i, ok := recent[path]; ok {
				score += max(1, 100-i)
			}
			top.offer(rankedFile{path, rel, score}, 200)
			return true
		}
		for _, path := range extra {
			if seen[path] {
				continue
			}
			seen[path] = true
			rel, _ := a.pathRel(a.root, path)
			key := strings.ToLower(a.pathToSlash(rel))
			consider(path, rel, key, a.pathBase(key))
		}
		normQuery := strings.Join(ranker.words, " ")
		var idxPtr *string
		if len(index.Paths) > 0 {
			idxPtr = &index.Paths[0]
		}
		sameIndex := idxPtr == s.lastIndexPtr && len(index.Paths) == s.lastIndexLen
		if normQuery == "" {
			// index.Paths is already sorted alphabetically and every non-recent path
			// scores 0, so stop as soon as we have filled the 200-item heap.
			s.lastIndexPtr = idxPtr
			s.lastIndexLen = len(index.Paths)
			s.lastNormQuery = ""
			s.lastMatches = nil
			nonRecentAdded := 0
			for i, path := range index.Paths {
				if seen[path] || i > 0 && index.Paths[i-1] == path {
					continue
				}
				consider(path, index.Rel[i], index.Keys[i], index.Bases[i])
				if _, isRecent := recent[path]; !isRecent {
					nonRecentAdded++
					if top.Len() >= 200 && nonRecentAdded >= 200 {
						break
					}
				}
			}
		} else if sameIndex && s.lastNormQuery != "" && strings.HasPrefix(normQuery, s.lastNormQuery) {
			nextMatches := s.lastMatches[:0]
			for _, i := range s.lastMatches {
				path := index.Paths[i]
				if seen[path] {
					continue
				}
				if consider(path, index.Rel[i], index.Keys[i], index.Bases[i]) {
					nextMatches = append(nextMatches, i)
				}
			}
			s.lastNormQuery = normQuery
			s.lastMatches = nextMatches
		} else {
			nextMatches := a.quickOpenMatchBuf[:0]
			for i, path := range index.Paths {
				if seen[path] || i > 0 && index.Paths[i-1] == path {
					continue
				}
				if consider(path, index.Rel[i], index.Keys[i], index.Bases[i]) {
					nextMatches = append(nextMatches, i)
				}
			}
			a.quickOpenMatchBuf = nextMatches
			s.lastIndexPtr = idxPtr
			s.lastIndexLen = len(index.Paths)
			s.lastNormQuery = normQuery
			s.lastMatches = nextMatches
		}
		best := top.sorted()
		m.Visible = nil
		for _, r := range best {
			detail := a.pathToSlash(a.pathDir(r.rel))
			if detail == "." {
				detail = "workspace"
			}
			if _, ok := recent[r.path]; ok {
				detail = "recent · " + detail
			}
			label := a.pathBase(r.path)
			m.Visible = append(m.Visible, item{Label: label, Detail: detail, Path: r.path, Matches: fuzzyMatchPositions(label, query)})
		}
		m.Empty = "No matching files"
		if s.Loading {
			m.Empty = "Indexing workspace…"
		}
		if s.Error != "" {
			m.Empty = s.Error
		}
	} else {
		path := query
		expanded := a.resolveOpenPath(s.Dir, path)
		dir, leaf := a.pathDir(expanded), a.pathBase(expanded)
		if path == "" {
			dir, leaf = s.Dir, ""
		} else if a.hasTrailingPathSep(path) || path == "~" {
			dir, leaf = expanded, ""
		}
		m.Subtitle = dir
		if s.ReadDir != dir {
			a.readOpenDirectory(m, dir)
			return
		}
		m.Visible = nil
		ranker := newFileRanker(leaf)
		rank := func(name string) (int, bool) {
			name = strings.ToLower(a.pathToSlash(name))
			return ranker.rank(name, a.pathBase(name))
		}
		var scores []int
		for _, entry := range s.Entries {
			if s.FolderOnly && !entry.Dir {
				continue
			}
			if _, ok := rank(entry.Name); !ok {
				continue
			}
			label, detail := entry.Name, "file"
			if entry.Dir {
				detail = "folder"
			}
			score, _ := rank(a.pathBase(entry.Path))
			m.Visible = append(m.Visible, item{Label: label, Detail: detail, Path: entry.Path, Dir: entry.Dir})
			scores = append(scores, score)
		}
		// Rank each entry once instead of twice per comparison.
		order := make([]int, len(m.Visible))
		for i := range order {
			order[i] = i
		}
		sort.SliceStable(order, func(i, j int) bool {
			x, y := m.Visible[order[i]], m.Visible[order[j]]
			if xs, ys := scores[order[i]], scores[order[j]]; leaf != "" && xs != ys {
				return xs > ys
			}
			if x.Dir != y.Dir {
				return x.Dir
			}
			return x.Path < y.Path
		})
		if len(order) > 0 {
			sorted := make([]item, len(order))
			for i, k := range order {
				sorted[i] = m.Visible[k]
			}
			m.Visible = sorted
		}
		m.Empty = "Folder is empty"
		if s.FolderOnly {
			m.Empty = "No subfolders · Enter or Open Folder opens this folder"
			if leaf != "" {
				m.Empty = "No matching folders"
			}
		} else if a.readOnly && leaf != "" {
			m.Empty = "No matching files (Read-Only)"
		}
		if s.Loading {
			m.Empty = "Reading folder…"
		} else if s.Error != "" {
			m.Empty = s.Error
		} else if !s.FolderOnly && !a.readOnly && len(m.Visible) == 0 && leaf != "" {
			m.Visible = []item{{Label: "New file: " + leaf, Detail: "unsaved buffer", Path: expanded}}
		}
	}
	m.Selected = 0
	m.Top = 0
	a.syncPickerPreview(m)
}
func (a *App) readOpenDirectory(m *modal, dir string) {
	s := m.openPicker()
	s.ReadDir = dir
	if !s.EditingPath {
		s.Path = dir
		s.PathCursor = len(dir)
	}
	s.Seq++
	seq := s.Seq
	s.Loading = true
	s.Error = ""
	s.Entries = nil
	m.Visible = nil
	m.Empty = "Reading folder…"
	ws := a.workspace()
	go func() {
		entries, e := ws.ReadDir(a.ctx, dir)
		var files []openEntry
		if e == nil {
			for _, d := range entries {
				entryPath := filepath.Join(dir, d.Name)
				files = append(files, openEntry{d.Name, entryPath, d.IsDir})
			}
		}
		a.post(func() {
			if a.modal != m || seq != s.Seq {
				return
			}
			s.Loading = false
			s.Entries = files
			if e != nil {
				s.Error = e.Error()
			}
			a.updateOpenModal(m)
		})
	}()
}
func (a *App) completeOpen(m *modal) {
	if m.Selected < 0 || m.Selected >= len(m.Visible) {
		return
	}
	it := m.Visible[m.Selected]
	s := m.openPicker()
	if s == nil {
		return
	}
	if !s.Quick && it.Dir {
		a.enterOpenDirectory(m, it.Path)
		return
	} else {
		_, line, col := splitOpenLocation(m.Input)
		base := s.Dir
		if s.Quick {
			base = a.root
		}
		rel, _ := a.pathRel(base, it.Path)
		m.Input = a.pathToSlash(rel)
		if line > 0 {
			m.Input += fmt.Sprintf(":%d:%d", line, col)
		}
	}
	m.Cursor = len(m.Input)
	a.updateOpenModal(m)
}
func (a *App) openFolderFromModal(m *modal, target string) {
	if err := a.openWorkspaceFolder(target); err != nil {
		m.Hint = err.Error()
	}
}

func (a *App) openCurrentFolderFromModal(m *modal) {
	s := m.openPicker()
	if s == nil || s.Quick {
		return
	}
	base := s.ReadDir
	if base == "" {
		base = s.Dir
	}
	target := base
	if s.EditingPath {
		target = a.resolveOpenPath(base, s.Path)
	}
	a.openFolderFromModal(m, target)
}

func (a *App) acceptOpen(m *modal, split bool) {
	s := m.openPicker()
	ws := a.workspace()
	if s.FolderOnly {
		trimmed := strings.TrimSpace(m.Input)
		target := ""
		if !s.Loading && m.Selected >= 0 && m.Selected < len(m.Visible) && m.Visible[m.Selected].Dir {
			target = m.Visible[m.Selected].Path
		}
		if trimmed != "" {
			literal := a.resolveOpenPath(s.Dir, trimmed)
			explicitDir := a.hasTrailingPathSep(trimmed) || trimmed == ".." || trimmed == "." || trimmed == "~"
			if target == "" || explicitDir {
				if st, e := ws.Stat(a.ctx, literal); e == nil && st.IsDir {
					target = literal
				} else if target == "" {
					target = literal
				}
			}
		} else if target == "" {
			target = s.ReadDir
			if target == "" {
				target = s.Dir
			}
		}
		a.openFolderFromModal(m, target)
		return
	}
	path := ""
	if m.Selected >= 0 && m.Selected < len(m.Visible) {
		path = m.Visible[m.Selected].Path
	}
	query, line, col := splitOpenLocation(strings.TrimSpace(m.Input))
	// A literal filename ending in :digits takes precedence over the jump suffix.
	rel, _ := a.pathRel(s.Dir, path)
	if path != "" && (m.Input == path || m.Input == a.pathBase(path) || m.Input == rel) {
		line, col = 0, 0
	}
	trimmedInput := strings.TrimSpace(m.Input)
	literal := a.resolveOpenPath(s.Dir, trimmedInput)
	if st, e := ws.Stat(a.ctx, literal); trimmedInput != "" && e == nil {
		if st.IsDir {
			if split && !s.Quick && (path == "" || s.Loading || a.hasTrailingPathSep(trimmedInput)) {
				a.openFolderFromModal(m, literal)
				return
			}
		} else if path == "" || s.Loading || m.Selected == 0 || path == literal {
			path = literal
			line, col = 0, 0
		}
	}
	if path == "" {
		candidate := a.resolveOpenPath(s.Dir, query)
		if st, e := ws.Stat(a.ctx, candidate); query != "" && e == nil {
			if st.IsDir {
				if split && !s.Quick {
					a.openFolderFromModal(m, candidate)
					return
				}
				a.enterOpenDirectory(m, candidate)
				return
			}
			path = candidate
		}
	}
	if path == "" {
		if split && !s.Quick {
			a.openCurrentFolderFromModal(m)
			return
		}
		if s.Quick {
			m.Hint = "Choose a file or enter a path · Esc closes"
		} else {
			m.Hint = "Click Open Folder or press Alt+Enter to open this folder · Esc closes"
		}
		return
	}
	if st, e := ws.Stat(a.ctx, path); e == nil && st.IsDir {
		if split && !s.Quick {
			a.openFolderFromModal(m, path)
			return
		}
		a.enterOpenDirectory(m, path)
		return
	}
	if st, e := ws.Stat(a.ctx, a.pathDir(path)); e != nil {
		m.Hint = e.Error()
		return
	} else if !st.IsDir {
		m.Hint = "Parent path is not a folder"
		return
	}
	if s.Quick || a.readOnly {
		if _, err := ws.Stat(a.ctx, path); err != nil {
			openBuffer := false
			for _, d := range a.docs {
				if d.Path == path {
					openBuffer = true
					break
				}
			}
			if !openBuffer {
				if !s.Quick && a.readOnly && os.IsNotExist(err) {
					m.Hint = "Read-Only mode · cannot create new file"
				} else {
					m.Hint = err.Error()
				}
				return
			}
		}
	}
	origin, hasOrigin := a.currentJumpLocation()
	oldActiveEditorID, oldActivePaneID, oldFocus := a.activeEditorID, a.activePaneID, a.focus
	wasComparing := a.comparing()
	var createdSplitPane *pane
	if split {
		eds := a.editorPanes()
		if len(eds) <= 1 {
			createdSplitPane = a.splitEditorAxis(splitHorizontal)
		} else {
			idx := 0
			for i, ed := range eds {
				if ed.ID == a.activeEditorID {
					idx = i
					break
				}
			}
			a.setActivePane(eds[(idx+1)%len(eds)])
		}
	}
	if e := a.open(path); e != nil {
		if createdSplitPane != nil {
			a.removePaneNode(createdSplitPane.ID)
		}
		a.activeEditorID, a.activePaneID, a.focus = oldActiveEditorID, oldActivePaneID, oldFocus
		a.syncLegacyMirrors()
		if a.comparison != nil {
			a.comparison.Active = wasComparing
		}
		m.Hint = e.Error()
		return
	}
	a.closeModal(true)
	if line > 0 {
		b := a.view().Doc.Buffer
		row := min(line-1, b.LineCount()-1)
		offset := text.Offset(b.Line(row), max(0, col-1), a.cfg.TabSize)
		a.view().Set(b.LineStart(row)+offset, false)
	}
	a.reveal()
	if s.Quick {
		a.recordJumpFrom(origin, hasOrigin)
	}
}
func (a *App) rememberFile(path string) {
	if path == "" {
		return
	}
	files := []string{path}
	for _, old := range a.recentFiles {
		if old != path {
			files = append(files, old)
		}
		if len(files) >= 30 {
			break
		}
	}
	a.recentFiles = files
}

func (a *App) enterOpenDirectory(m *modal, dir string) {
	s := m.openPicker()
	s.Dir = dir
	s.Path = dir
	s.PathCursor = len(dir)
	s.EditingPath = false
	s.SelectPath = false
	m.Input = ""
	m.Cursor = 0
	m.Hint = a.openModalHint(s.Quick, s.FolderOnly)
	a.updateOpenModal(m)
}
func (a *App) openParent(m *modal) {
	s := m.openPicker()
	if s.Quick {
		return
	}
	dir := s.ReadDir
	if dir == "" {
		dir = s.Dir
	}
	if parent := a.pathDir(dir); parent != dir {
		a.enterOpenDirectory(m, parent)
	}
}
func (a *App) submitOpenPath(m *modal) {
	s := m.openPicker()
	base := s.ReadDir
	if base == "" {
		base = s.Dir
	}
	dir := a.resolveOpenPath(base, s.Path)
	st, err := a.workspace().Stat(a.ctx, dir)
	if err != nil {
		m.Hint = err.Error()
		s.EditingPath = true
		return
	}
	if !st.IsDir {
		m.Hint = "Choose a folder for the path; use the file field to open a file"
		s.EditingPath = true
		return
	}
	a.enterOpenDirectory(m, dir)
}
func (a *App) insertOpenPath(m *modal, value string) {
	s := m.openPicker()
	if s.SelectPath {
		s.Path = ""
		s.PathCursor = 0
		s.SelectPath = false
	}
	value = strings.NewReplacer("\r", " ", "\n", " ", "\t", " ").Replace(value)
	s.Path = s.Path[:s.PathCursor] + value + s.Path[s.PathCursor:]
	s.PathCursor += len(value)
}
func (a *App) openPathKey(m *modal, e *tcell.EventKey, name string) bool {
	s := m.openPicker()
	if s == nil || s.Quick {
		return false
	}
	switch name {
	case "ctrl+l":
		s.EditingPath = true
		s.SelectPath = true
		s.PathCursor = len(s.Path)
		return true
	case "alt+up":
		a.openParent(m)
		return true
	case "alt+enter":
		a.openCurrentFolderFromModal(m)
		return true
	}
	if !s.EditingPath {
		if name == "shift+tab" {
			s.EditingPath = true
			s.SelectPath = true
			s.PathCursor = len(s.Path)
			return true
		}
		return false
	}
	switch name {
	case "enter":
		a.submitOpenPath(m)
	case "ctrl+enter":
		a.openCurrentFolderFromModal(m)
	case "escape":
		s.EditingPath = false
		s.SelectPath = false
		s.Path = s.ReadDir
		s.PathCursor = len(s.Path)
	case "tab", "shift+tab":
		s.EditingPath = false
		s.SelectPath = false
	case "ctrl+v":
		a.readClipboard()
	case "ctrl+a":
		s.SelectPath = true
		s.PathCursor = len(s.Path)
	case "ctrl+u":
		s.Path = ""
		s.PathCursor = 0
		s.SelectPath = false
	case "left":
		if s.SelectPath {
			s.PathCursor = 0
		} else {
			s.PathCursor = text.Prev(s.Path, s.PathCursor)
		}
		s.SelectPath = false
	case "right":
		if s.SelectPath {
			s.PathCursor = len(s.Path)
		} else {
			s.PathCursor = text.Next(s.Path, s.PathCursor)
		}
		s.SelectPath = false
	case "home":
		s.PathCursor = 0
		s.SelectPath = false
	case "end", "ctrl+e":
		s.PathCursor = len(s.Path)
		s.SelectPath = false
	case "backspace", "backspace2", "delete":
		if s.SelectPath {
			s.Path = ""
			s.PathCursor = 0
			s.SelectPath = false
			break
		}
		if name == "delete" {
			end := text.Next(s.Path, s.PathCursor)
			s.Path = s.Path[:s.PathCursor] + s.Path[end:]
		} else {
			start := text.Prev(s.Path, s.PathCursor)
			s.Path = s.Path[:start] + s.Path[s.PathCursor:]
			s.PathCursor = start
		}
	default:
		if e.Str() != "" && e.Modifiers()&(tcell.ModCtrl|tcell.ModAlt|tcell.ModMeta) == 0 {
			a.insertOpenPath(m, e.Str())
		}
	}
	return true
}
func (a *App) openNavigationMouse(m *modal, x, y int, fresh bool) bool {
	s := m.openPicker()
	if s == nil || s.Quick || !fresh {
		return false
	}
	switch {
	case s.UpRect.contains(x, y):
		a.openParent(m)
	case s.GoRect.contains(x, y):
		a.submitOpenPath(m)
	case s.FolderRect.contains(x, y):
		a.openCurrentFolderFromModal(m)
	case s.PathRect.contains(x, y):
		s.EditingPath = true
		s.SelectPath = false
		offset := text.Snap(s.Path, min(s.PathOffset, len(s.Path)))
		s.PathCursor = offset + text.Offset(s.Path[offset:], x-s.PathRect.X, a.cfg.TabSize)
	case m.InputRect.contains(x, y):
		s.EditingPath = false
		s.SelectPath = false
		m.Cursor = m.InputOffset + text.Offset(m.Input[m.InputOffset:], x-m.InputRect.X, a.cfg.TabSize)
	default:
		return false
	}
	return true
}
func (a *App) drawOpenNavigation(m *modal, r rect) {
	s := m.openPicker()
	s.UpRect = rect{}
	s.GoRect = rect{}
	s.FolderRect = rect{}
	s.PathRect = rect{}
	if r.W < 14 {
		return
	}
	upWidth := 6
	if r.W < 28 {
		upWidth = 3
	}
	s.UpRect = rect{r.X, r.Y, upWidth, 1}
	folderLabel := ""
	folderWidth := 0
	if r.W >= 54 {
		folderLabel, folderWidth = "Open Folder", 13
	} else if r.W >= 38 {
		folderLabel, folderWidth = "Folder", 8
	} else if r.W >= 28 {
		folderLabel, folderWidth = "Open", 6
	}
	if folderWidth > 0 {
		s.FolderRect = rect{r.X + r.W - folderWidth, r.Y, folderWidth, 1}
		s.GoRect = rect{s.FolderRect.X - 5, r.Y, 4, 1}
		s.PathRect = rect{r.X + upWidth + 1, r.Y, max(1, s.GoRect.X-(r.X+upWidth+1)-1), 1}
	} else {
		s.GoRect = rect{r.X + r.W - 4, r.Y, 4, 1}
		s.PathRect = rect{r.X + upWidth + 1, r.Y, max(1, r.W-upWidth-6), 1}
	}
	upLabel, upCompact := "↑ Up", "↑"
	if a.effectiveActivityIcons() == "ascii" {
		upLabel, upCompact = "^ Up", "^"
	}
	navButtons := []struct {
		r        rect
		label    string
		disabled bool
		primary  bool
	}{
		{s.UpRect, upLabel, a.pathDir(s.ReadDir) == s.ReadDir, false},
		{s.GoRect, "Go", false, false},
	}
	if folderWidth > 0 {
		navButtons = append(navButtons, struct {
			r        rect
			label    string
			disabled bool
			primary  bool
		}{s.FolderRect, folderLabel, false, true})
	}
	for _, b := range navButtons {
		label := b.label
		if b.r.W == 3 {
			label = upCompact
		}
		st := a.base.Background(a.colors.raised)
		if b.primary {
			st = st.Background(a.accent.GetForeground()).Foreground(a.colors.onAccent).Bold(true)
		}
		if b.disabled {
			st = a.chrome.Foreground(a.colors.disabled)
		}
		a.fill(b.r, st)
		a.put(b.r.X+1, b.r.Y, b.r.W-2, label, st.Bold(!b.disabled))
		if !b.disabled {
			a.put(b.r.X, b.r.Y, 1, "▏", st.Foreground(mix(st.GetBackground(), a.base.GetForeground(), 26)))
			a.put(b.r.X+b.r.W-1, b.r.Y, 1, "▕", st.Foreground(a.colors.shadow))
		}
	}
	st := a.inputStyle(s.EditingPath)
	if s.EditingPath && s.SelectPath {
		st = st.Background(a.colors.selection)
	}
	a.fill(s.PathRect, st)
	offset := 0
	if s.EditingPath {
		if col := text.Width(s.Path[:s.PathCursor], a.cfg.TabSize); col >= s.PathRect.W {
			offset = text.Offset(s.Path, col-s.PathRect.W+1, a.cfg.TabSize)
		}
	} else if text.Width(s.Path, a.cfg.TabSize) > s.PathRect.W {
		offset = text.Offset(s.Path, text.Width(s.Path, a.cfg.TabSize)-s.PathRect.W, a.cfg.TabSize)
	}
	s.PathOffset = offset
	a.put(s.PathRect.X, s.PathRect.Y, s.PathRect.W, s.Path[offset:], st)
	if s.EditingPath {
		a.screen.ShowCursor(s.PathRect.X+text.Width(s.Path[offset:s.PathCursor], a.cfg.TabSize), s.PathRect.Y)
	}
}
