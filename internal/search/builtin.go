package search

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"regexp/syntax"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// MatchGlob matches path segments independently: * never crosses /, while ** does.
func MatchGlob(pattern, name string) bool {
	pattern = strings.TrimPrefix(filepath.ToSlash(pattern), "./")
	name = filepath.ToSlash(name)
	anchored := strings.HasPrefix(pattern, "/")
	pattern = strings.TrimPrefix(pattern, "/")
	if !anchored && !strings.Contains(pattern, "/") {
		ok, _ := path.Match(pattern, path.Base(name))
		return ok
	}
	return globSegments(strings.Split(pattern, "/"), strings.Split(name, "/"))
}

func globSegments(p, n []string) bool {
	if len(p) == 0 {
		return len(n) == 0
	}
	if p[0] == "**" {
		if globSegments(p[1:], n) {
			return true
		}
		return len(n) > 0 && globSegments(p, n[1:])
	}
	if len(n) == 0 {
		return false
	}
	ok, _ := path.Match(p[0], n[0])
	return ok && globSegments(p[1:], n[1:])
}

type ignoreRule struct {
	base, pattern     string
	negate, directory bool
	prefix            string
	simple            bool
	name              globPart
	segments          []globPart
}

type globPart struct {
	kind    byte // '=' literal, '>' "*suffix", '<' "prefix*", '*' any, 'm' path.Match, '!' "**"
	pattern string
	literal string
}

func compileGlobPart(pattern string) globPart {
	g := globPart{kind: 'm', pattern: pattern}
	meta := func(s string) bool { return strings.ContainsAny(s, "*?[\\") }
	switch {
	case pattern == "**":
		g.kind = '!'
	case pattern == "*":
		g.kind = '*'
	case !meta(pattern):
		g.kind, g.literal = '=', pattern
	case strings.HasPrefix(pattern, "*") && !meta(pattern[1:]):
		g.kind, g.literal = '>', pattern[1:]
	case strings.HasSuffix(pattern, "*") && !meta(pattern[:len(pattern)-1]):
		g.kind, g.literal = '<', pattern[:len(pattern)-1]
	}
	return g
}

func (g globPart) match(element string) bool {
	switch g.kind {
	case '=':
		return element == g.literal
	case '>':
		return strings.HasSuffix(element, g.literal)
	case '<':
		return strings.HasPrefix(element, g.literal)
	case '*':
		return true
	}
	ok, _ := path.Match(g.pattern, element)
	return ok
}

func compiledSegments(p []globPart, n []string) bool {
	if len(p) == 0 {
		return len(n) == 0
	}
	if p[0].kind == '!' {
		if compiledSegments(p[1:], n) {
			return true
		}
		return len(n) > 0 && compiledSegments(p, n[1:])
	}
	return len(n) > 0 && p[0].match(n[0]) && compiledSegments(p[1:], n[1:])
}

func readIgnores(dir string, inherited []ignoreRule) []ignoreRule {
	rules := append([]ignoreRule(nil), inherited...)
	for _, name := range []string{".gitignore", ".ignore", ".rgignore"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimRight(line, "\r ")
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			rule := ignoreRule{base: dir, prefix: dir + string(filepath.Separator)}
			if strings.HasPrefix(line, "!") {
				rule.negate = true
				line = line[1:]
			}
			if strings.HasPrefix(line, `\#`) || strings.HasPrefix(line, `\!`) {
				line = line[1:]
			}
			rule.directory = strings.HasSuffix(line, "/")
			rule.pattern = strings.TrimSuffix(line, "/")
			pattern := strings.TrimPrefix(filepath.ToSlash(rule.pattern), "./")
			anchored := strings.HasPrefix(pattern, "/")
			pattern = strings.TrimPrefix(pattern, "/")
			rule.simple = !anchored && !strings.Contains(pattern, "/")
			if rule.simple {
				rule.name = compileGlobPart(pattern)
			} else {
				for _, part := range strings.Split(pattern, "/") {
					rule.segments = append(rule.segments, compileGlobPart(part))
				}
			}
			rules = append(rules, rule)
		}
	}
	return rules
}

func isIgnored(filename, name string, directory bool, rules []ignoreRule) bool {
	ignored := false
	base, segments, relOK := "", []string(nil), false
	for _, rule := range rules {
		if rule.directory && !directory || rule.negate != ignored {
			continue
		}
		var ok bool
		if rule.simple {
			ok = rule.name.match(name)
		} else {
			if segments == nil || rule.base != base {
				base = rule.base
				rel, found := strings.CutPrefix(filename, rule.prefix)
				relOK = true
				if !found {
					var err error
					rel, err = filepath.Rel(rule.base, filename)
					relOK = err == nil
				}
				segments = strings.Split(filepath.ToSlash(rel), "/")
			}
			ok = relOK && compiledSegments(rule.segments, segments)
		}
		if ok {
			ignored = !rule.negate
		}
	}
	return ignored
}

// PathAllowed checks Include/Exclude globs for a workspace-relative path.
func PathAllowed(rel string, options Options) bool {
	included := strings.TrimSpace(options.Include) == ""
	for _, g := range strings.Split(options.Include, ",") {
		if g = strings.TrimSpace(g); g != "" && MatchGlob(g, rel) {
			included = true
		}
	}
	if !included {
		return false
	}
	for _, g := range strings.Split(options.Exclude, ",") {
		if g = strings.TrimSpace(g); g != "" && MatchGlob(strings.TrimSuffix(g, "/"), rel) {
			return false
		}
		for dir := path.Dir(filepath.ToSlash(rel)); dir != "." && dir != "/"; dir = path.Dir(dir) {
			if g != "" && MatchGlob(strings.TrimSuffix(g, "/"), dir) {
				return false
			}
		}
	}
	return true
}

func patternString(query string, options Options) string {
	pattern := query
	if !options.Regex {
		pattern = regexp.QuoteMeta(pattern)
	}
	if !options.Case && strings.IndexFunc(query, unicode.IsUpper) < 0 {
		pattern = "(?i)" + pattern
	}
	return pattern
}

// CompilePattern builds the Go regexp matching query under options.
func CompilePattern(query string, options Options) (*regexp.Regexp, error) {
	return regexp.Compile(patternString(query, options))
}

func wordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsMark(r) || unicode.Is(unicode.Pc, r) || r == '\u200c' || r == '\u200d'
}

// WholeWord reports whether line[start:end] sits on Unicode word boundaries.
func WholeWord(line string, start, end int) bool {
	before, _ := utf8.DecodeLastRuneInString(line[:start])
	after, _ := utf8.DecodeRuneInString(line[end:])
	return (start == 0 || !wordRune(before)) && (end == len(line) || !wordRune(after))
}

type searchJob struct {
	filename string
	err      error
	done     chan searchFileResult
}

type searchFileResult struct {
	hits []Hit
	err  error
}

// Builtin walks root depth-first in directory order, scanning files on several
// workers and committing results strictly in walk order.
func Builtin(ctx context.Context, root, query string, options Options, publish func([]Hit)) ([]Hit, bool, error) {
	return BuiltinWithCache(ctx, root, query, options, CacheFromContext(ctx), publish)
}

var errTreeTooLarge = errors.New("workspace file count exceeds search cache limit")

// walkSearchFiles collects non-hidden regular files under root in deterministic
// walk order while honoring nested .gitignore/.ignore/.rgignore rules.
func walkSearchFiles(ctx context.Context, root string) ([]string, error) {
	return walkSearchFilesLimit(ctx, root, 0)
}

func walkSearchFilesBounded(ctx context.Context, root string) ([]string, error) {
	return walkSearchFilesLimit(ctx, root, maxCachedTreeEntries)
}

func walkSearchFilesLimit(ctx context.Context, root string, maxFiles int) ([]string, error) {
	var files []string
	var walk func(string, []ignoreRule) error
	walk = func(dir string, inherited []ignoreRule) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		rules := readIgnores(dir, inherited)
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			name := entry.Name()
			if strings.HasPrefix(name, ".") || entry.Type()&os.ModeSymlink != 0 {
				continue
			}
			filename := filepath.Join(dir, name)
			if isIgnored(filename, name, entry.IsDir(), rules) {
				continue
			}
			if entry.IsDir() {
				if err := walk(filename, rules); err != nil {
					return err
				}
				continue
			}
			if !entry.Type().IsRegular() {
				continue
			}
			files = append(files, filename)
			if maxFiles > 0 && len(files) > maxFiles {
				return errTreeTooLarge
			}
		}
		return nil
	}
	if err := walk(root, nil); err != nil {
		return nil, err
	}
	return files, nil
}

// BuiltinWithCache executes the pure-Go search engine using cache when non-nil
// and enabled, accelerating repeated searches with in-memory tree & file bytes.
func BuiltinWithCache(ctx context.Context, root, query string, options Options, cache *WorkspaceCache, publish func([]Hit)) ([]Hit, bool, error) {
	pattern, err := CompilePattern(query, options)
	if err != nil {
		return nil, false, err
	}
	prefilter := newPrefilter(query, options, pattern)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	// Fast cached-tree path when an active recursive watcher backs root.
	if cache != nil && cache.Enabled() && cache.HasActiveWatcher(root) {
		files, err := cache.GetOrBuildTree(ctx, root, false, walkSearchFilesBounded)
		if err == nil {
			return searchFileListWithCache(ctx, root, files, pattern, prefilter, options, cache, publish)
		}
		if !errors.Is(err, errTreeTooLarge) {
			return nil, false, err
		}
	}

	workers := min(runtime.GOMAXPROCS(0), 8)
	jobs := make(chan searchJob, 4*workers)
	ordered := make(chan searchJob, 4*workers)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for job := range jobs {
				var r searchFileResult
				r.err = scanFileWithCache(ctx, job.filename, pattern, prefilter, options.Word, cache, func(hit Hit) bool {
					r.hits = append(r.hits, hit)
					return len(r.hits) < Limit
				})
				job.done <- r
			}
		}()
	}
	go func() {
		defer close(ordered)
		defer close(jobs)
		submit := func(job searchJob) bool {
			job.done = make(chan searchFileResult, 1)
			if job.err != nil {
				job.done <- searchFileResult{err: job.err}
			} else {
				select {
				case jobs <- job:
				case <-ctx.Done():
					return false
				}
			}
			select {
			case ordered <- job:
				return true
			case <-ctx.Done():
				return false
			}
		}
		var walk func(string, []ignoreRule) bool
		walk = func(dir string, inherited []ignoreRule) bool {
			if ctx.Err() != nil {
				return false
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				submit(searchJob{err: err})
				return false
			}
			rules := readIgnores(dir, inherited)
			for _, entry := range entries {
				if ctx.Err() != nil {
					return false
				}
				name := entry.Name()
				if strings.HasPrefix(name, ".") || entry.Type()&os.ModeSymlink != 0 {
					continue
				}
				filename := filepath.Join(dir, name)
				if isIgnored(filename, name, entry.IsDir(), rules) {
					continue
				}
				if entry.IsDir() {
					if !walk(filename, rules) {
						return false
					}
					continue
				}
				if !entry.Type().IsRegular() {
					continue
				}
				rel, _ := filepath.Rel(root, filename)
				if !PathAllowed(filepath.ToSlash(rel), options) {
					continue
				}
				if !submit(searchJob{filename: filename}) {
					return false
				}
			}
			return true
		}
		walk(root, nil)
	}()
	defer wg.Wait()
	var results []Hit
	lastPublish := time.Now()
	for job := range ordered {
		r := <-job.done
		for _, hit := range r.hits {
			results = append(results, hit)
			if publish != nil && (len(results)%64 == 0 || time.Since(lastPublish) > 100*time.Millisecond) {
				publish(append([]Hit(nil), results...))
				lastPublish = time.Now()
			}
			if len(results) >= Limit {
				cancel()
				return results, true, nil
			}
		}
		if r.err != nil {
			cancel()
			return results, false, r.err
		}
	}
	return results, false, ctx.Err()
}

type prefilterFunc func([]byte) bool

type requiredLiteral struct {
	text     string
	foldCase bool
}

func collectRequiredLiterals(re *syntax.Regexp, out *[]requiredLiteral) {
	if re == nil {
		return
	}
	switch re.Op {
	case syntax.OpLiteral:
		if len(re.Rune) > 0 {
			*out = append(*out, requiredLiteral{
				text:     string(re.Rune),
				foldCase: re.Flags&syntax.FoldCase != 0,
			})
		}
	case syntax.OpCapture, syntax.OpPlus:
		if len(re.Sub) == 1 {
			collectRequiredLiterals(re.Sub[0], out)
		}
	case syntax.OpRepeat:
		if re.Min >= 1 && len(re.Sub) == 1 {
			collectRequiredLiterals(re.Sub[0], out)
		}
	case syntax.OpConcat:
		for _, sub := range re.Sub {
			collectRequiredLiterals(sub, out)
		}
	}
}

func buildLiteralPrefilter(lit requiredLiteral) (fn prefilterFunc, folded bool, exoticCount int, ok bool) {
	if lit.text == "" {
		return nil, false, 0, false
	}
	for _, r := range lit.text {
		if r == utf8.RuneError {
			return nil, false, 0, false
		}
	}
	if !lit.foldCase {
		needle := []byte(lit.text)
		return func(data []byte) bool {
			return bytes.Contains(data, needle)
		}, false, 0, true
	}
	var exotic [][]byte
	var seenExotic map[rune]bool
	hasFold := false
	// Non-ASCII runes with no SimpleFold variants (e.g. CJK) only match their exact
	// UTF-8 bytes under (?i); lowerASCII leaves bytes >= 0x80 untouched so
	// containsFoldASCII compares them byte-for-byte safely. Only non-ASCII runes
	// that actually have case-fold variants (e.g. é/É) disable prefiltering.
	for _, r := range lit.text {
		ascii := r < utf8.RuneSelf && unicode.IsLetter(r)
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			hasFold = true
			if !ascii {
				return nil, false, 0, false
			}
			if f >= utf8.RuneSelf {
				if seenExotic == nil {
					seenExotic = make(map[rune]bool)
				}
				if !seenExotic[f] {
					seenExotic[f] = true
					exotic = append(exotic, []byte(string(f)))
				}
			}
		}
	}
	if !hasFold {
		needle := []byte(lit.text)
		return func(data []byte) bool {
			return bytes.Contains(data, needle)
		}, false, 0, true
	}
	needle := []byte(lit.text)
	for i, c := range needle {
		needle[i] = lowerASCII(c)
	}
	return func(data []byte) bool {
		for _, e := range exotic {
			if bytes.Contains(data, e) {
				return true
			}
		}
		return containsFoldASCII(data, needle)
	}, true, len(exotic), true
}

func newRegexPrefilter(query string, options Options) prefilterFunc {
	re, err := syntax.Parse(patternString(query, options), syntax.Perl)
	if err != nil {
		return nil
	}
	var literals []requiredLiteral
	collectRequiredLiterals(re, &literals)
	var (
		best       prefilterFunc
		bestLen    int
		bestFolded bool
		bestExotic int
	)
	for _, lit := range literals {
		fn, folded, exotic, ok := buildLiteralPrefilter(lit)
		if !ok {
			continue
		}
		n := len(lit.text)
		better := best == nil ||
			n > bestLen ||
			(n == bestLen && !folded && bestFolded) ||
			(n == bestLen && folded == bestFolded && exotic < bestExotic)
		if better {
			best = fn
			bestLen = n
			bestFolded = folded
			bestExotic = exotic
		}
	}
	return best
}

func newPrefilter(query string, options Options, pattern *regexp.Regexp) prefilterFunc {
	if query == "" {
		return nil
	}
	if options.Regex {
		return newRegexPrefilter(query, options)
	}
	if options.Case || strings.IndexFunc(query, unicode.IsUpper) >= 0 {
		return pattern.Match
	}
	needle := []byte(query)
	var exotic [][]byte
	for _, r := range query {
		ascii := r < utf8.RuneSelf && unicode.IsLetter(r)
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			if !ascii {
				return pattern.Match
			}
			if f >= utf8.RuneSelf {
				exotic = append(exotic, []byte(string(f)))
			}
		}
	}
	for i, c := range needle {
		needle[i] = lowerASCII(c)
	}
	return func(data []byte) bool {
		for _, e := range exotic {
			if bytes.Contains(data, e) {
				return pattern.Match(data)
			}
		}
		return containsFoldASCII(data, needle)
	}
}

func lowerASCII(c byte) byte {
	if 'A' <= c && c <= 'Z' {
		return c + 'a' - 'A'
	}
	return c
}

func containsFoldASCII(data, needle []byte) bool {
	at := rareByte(needle)
	lo := needle[at]
	up := lo
	if 'a' <= lo && lo <= 'z' {
		up = lo - 'a' + 'A'
	}
	nextLo, nextUp := -1, -1
	for i := at; i+len(needle)-at <= len(data); {
		if nextLo < i {
			if nextLo = bytes.IndexByte(data[i:], lo); nextLo >= 0 {
				nextLo += i
			} else {
				nextLo = len(data)
			}
		}
		if up == lo {
			nextUp = len(data)
		} else if nextUp < i {
			if nextUp = bytes.IndexByte(data[i:], up); nextUp >= 0 {
				nextUp += i
			} else {
				nextUp = len(data)
			}
		}
		j := min(nextLo, nextUp)
		if j == len(data) {
			return false
		}
		if start := j - at; start >= 0 && start+len(needle) <= len(data) && equalFoldASCII(data[start:start+len(needle)], needle) {
			return true
		}
		i = j + 1
	}
	return false
}

func equalFoldASCII(s, lower []byte) bool {
	for i, c := range lower {
		if lowerASCII(s[i]) != c {
			return false
		}
	}
	return true
}

func rareByte(needle []byte) int {
	const common = " etaoinsrhldcumfpgwybvk\n\t()=;.,_\"/:-0123456789{}"
	best, rank := 0, -1
	for i, c := range needle {
		r := strings.IndexByte(common, lowerASCII(c))
		if r < 0 {
			return i
		}
		if rank < 0 || r > rank {
			best, rank = i, r
		}
	}
	return best
}

const wholeFileLimit = 64 << 20

func searchFileListWithCache(ctx context.Context, root string, files []string, pattern *regexp.Regexp, prefilter prefilterFunc, options Options, cache *WorkspaceCache, publish func([]Hit)) ([]Hit, bool, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	workers := min(runtime.GOMAXPROCS(0), 8)
	jobs := make(chan searchJob, 4*workers)
	ordered := make(chan searchJob, 4*workers)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for job := range jobs {
				var r searchFileResult
				r.err = scanFileWithCache(ctx, job.filename, pattern, prefilter, options.Word, cache, func(hit Hit) bool {
					r.hits = append(r.hits, hit)
					return len(r.hits) < Limit
				})
				if os.IsNotExist(r.err) {
					r.err = nil
				}
				job.done <- r
			}
		}()
	}
	go func() {
		defer close(ordered)
		defer close(jobs)
		hasFilter := strings.TrimSpace(options.Include) != "" || strings.TrimSpace(options.Exclude) != ""
		for _, filename := range files {
			if ctx.Err() != nil {
				return
			}
			if hasFilter {
				rel, _ := filepath.Rel(root, filename)
				if !PathAllowed(filepath.ToSlash(rel), options) {
					continue
				}
			}
			job := searchJob{filename: filename, done: make(chan searchFileResult, 1)}
			select {
			case jobs <- job:
			case <-ctx.Done():
				return
			}
			select {
			case ordered <- job:
			case <-ctx.Done():
				return
			}
		}
	}()
	defer wg.Wait()
	var results []Hit
	lastPublish := time.Now()
	for job := range ordered {
		r := <-job.done
		for _, hit := range r.hits {
			results = append(results, hit)
			if publish != nil && (len(results)%64 == 0 || time.Since(lastPublish) > 100*time.Millisecond) {
				publish(append([]Hit(nil), results...))
				lastPublish = time.Now()
			}
			if len(results) >= Limit {
				cancel()
				return results, true, nil
			}
		}
		if r.err != nil {
			cancel()
			return results, false, r.err
		}
	}
	return results, false, ctx.Err()
}

func scanFileWithCache(ctx context.Context, filename string, pattern *regexp.Regexp, prefilter prefilterFunc, whole bool, cache *WorkspaceCache, emit func(Hit) bool) error {
	if cache != nil && cache.Enabled() {
		res, err := cache.ReadForSearch(filename)
		if err != nil {
			return err
		}
		switch res.Kind {
		case SearchReadSkipBinary:
			return nil
		case SearchReadBytes:
			return scanBytes(ctx, filename, res.Data, pattern, prefilter, whole, emit)
		}
	}
	return scanFile(ctx, filename, pattern, prefilter, whole, emit)
}

var searchFileBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, 0, 64*1024)
		return &b
	},
}

func scanBytes(ctx context.Context, filename string, data []byte, pattern *regexp.Regexp, prefilter prefilterFunc, whole bool, emit func(Hit) bool) error {
	if len(data) == 0 {
		return nil
	}
	if bytes.IndexByte(data[:min(len(data), 8192)], 0) >= 0 {
		return nil
	}
	if prefilter != nil && !prefilter(data) {
		return nil
	}
	line := 0
	for len(data) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		var rawLine []byte
		if nl := bytes.IndexByte(data, '\n'); nl >= 0 {
			rawLine = data[:nl]
			data = data[nl+1:]
		} else {
			rawLine = data
			data = nil
		}
		if len(rawLine) > 0 && rawLine[len(rawLine)-1] == '\r' {
			rawLine = rawLine[:len(rawLine)-1]
		}
		if bytes.IndexByte(rawLine, 0) >= 0 {
			return nil
		}
		matches := pattern.FindAllIndex(rawLine, -1)
		if len(matches) > 0 {
			if !utf8.Valid(rawLine) {
				line++
				continue
			}
			source := string(rawLine)
			for _, match := range matches {
				if whole && !WholeWord(source, match[0], match[1]) {
					continue
				}
				if !emit(Hit{Path: filename, Text: source, Line: line, Column: match[0], End: match[1]}) {
					return nil
				}
			}
		}
		line++
	}
	return nil
}

func scanFile(ctx context.Context, filename string, pattern *regexp.Regexp, prefilter prefilterFunc, whole bool, emit func(Hit) bool) error {
	file, err := os.Open(filename)
	if err != nil {
		return err
	}
	defer file.Close()
	if st, err := file.Stat(); err == nil && st.Size() <= wholeFileLimit {
		size := int(st.Size())
		if size == 0 {
			return nil
		}
		bufPtr := searchFileBufPool.Get().(*[]byte)
		buf := *bufPtr
		// Reserve size+1 so a single Read detects exact EOF without extra syscalls
		// while still handling files that grew slightly after Stat.
		if cap(buf) < size+1 {
			buf = make([]byte, 0, size+1)
		}
		buf = buf[:0]
		for {
			if len(buf) == cap(buf) {
				if len(buf) >= wholeFileLimit {
					// File grew beyond wholeFileLimit while reading; fall back to streaming.
					if cap(buf) <= 2*1024*1024 {
						*bufPtr = buf[:0]
						searchFileBufPool.Put(bufPtr)
					}
					if _, seekErr := file.Seek(0, io.SeekStart); seekErr != nil {
						return seekErr
					}
					goto streamFile
				}
				grown := make([]byte, len(buf), min(wholeFileLimit+1, cap(buf)*2))
				copy(grown, buf)
				buf = grown
			}
			n, rerr := file.Read(buf[len(buf):cap(buf)])
			buf = buf[:len(buf)+n]
			if rerr == io.EOF {
				break
			}
			if rerr != nil {
				if cap(buf) <= 2*1024*1024 {
					*bufPtr = buf[:0]
					searchFileBufPool.Put(bufPtr)
				}
				return rerr
			}
		}
		scanErr := scanBytes(ctx, filename, buf, pattern, prefilter, whole, emit)
		if cap(buf) <= 2*1024*1024 {
			*bufPtr = buf[:0]
			searchFileBufPool.Put(bufPtr)
		}
		return scanErr
	}
streamFile:
	reader := bufio.NewReader(file)
	prefix, _ := reader.Peek(8192)
	if bytes.IndexByte(prefix, 0) >= 0 {
		return nil
	}
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), 4*1024*1024)
	line := 0
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return err
		}
		rawLine := scanner.Bytes()
		if bytes.IndexByte(rawLine, 0) >= 0 {
			return nil
		}
		matches := pattern.FindAllIndex(rawLine, -1)
		if len(matches) > 0 {
			if !utf8.Valid(rawLine) {
				line++
				continue
			}
			source := string(rawLine)
			for _, match := range matches {
				if whole && !WholeWord(source, match[0], match[1]) {
					continue
				}
				if !emit(Hit{Path: filename, Text: source, Line: line, Column: match[0], End: match[1]}) {
					return nil
				}
			}
		}
		line++
	}
	return scanner.Err()
}
