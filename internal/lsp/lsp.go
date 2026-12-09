// Package lsp is a stdio LSP client. The UI never blocks on a server request;
// each client sends ordered messages and waits for request responses concurrently.
package lsp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"os/exec"
	stdpath "path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sourcegraph/jsonrpc2"
	"sunbook/internal/config"
	"sunbook/internal/text"
	"sunbook/internal/toolpath"
)

type Position struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}
type Range struct {
	Start Position `json:"start"`
	End   Position `json:"end"`
}
type TextEdit struct {
	Range   Range  `json:"range"`
	NewText string `json:"newText"`
}

// ContentChange is one didChange entry; a nil Range replaces the whole document.
type ContentChange struct {
	Range *Range `json:"range,omitempty"`
	Text  string `json:"text"`
}
type Diagnostic struct {
	Range    Range  `json:"range"`
	Severity int    `json:"severity,omitempty"`
	Code     any    `json:"code,omitempty"`
	Source   string `json:"source,omitempty"`
	Message  string `json:"message"`
}
type Diagnostics struct {
	URI         string       `json:"uri"`
	Version     *int         `json:"version"`
	Diagnostics []Diagnostic `json:"diagnostics"`
}
type Location struct {
	URI                  string `json:"uri"`
	Range                Range  `json:"range"`
	TargetURI            string `json:"targetUri"`
	TargetRange          Range  `json:"targetRange"`
	TargetSelectionRange Range  `json:"targetSelectionRange"`
}

// ProgressEvent represents one LSP $/progress work-done notification.
type ProgressEvent struct {
	Token      string
	Kind       string // "begin", "report", "end"
	Title      string
	Message    string
	Percentage *int
}

type CompletionLabelDetails struct {
	Detail      string `json:"detail,omitempty"`
	Description string `json:"description,omitempty"`
}

type CompletionTextEdit struct {
	Range   *Range `json:"range"`
	Insert  *Range `json:"insert"`
	Replace *Range `json:"replace"`
	NewText string `json:"newText"`
}

type Completion struct {
	Label               string                  `json:"label"`
	LabelDetails        *CompletionLabelDetails `json:"labelDetails,omitempty"`
	Kind                int                     `json:"kind,omitempty"`
	Tags                []int                   `json:"tags,omitempty"`
	Detail              string                  `json:"detail"`
	Documentation       string                  `json:"-"`
	RawDocumentation    json.RawMessage         `json:"documentation,omitempty"`
	FilterText          string                  `json:"filterText,omitempty"`
	SortText            string                  `json:"sortText,omitempty"`
	Preselect           bool                    `json:"preselect,omitempty"`
	Deprecated          bool                    `json:"deprecated,omitempty"`
	InsertText          string                  `json:"insertText"`
	InsertTextFormat    int                     `json:"insertTextFormat"`
	Data                json.RawMessage         `json:"data,omitempty"`
	TextEdit            *CompletionTextEdit     `json:"textEdit"`
	TextEditText        string                  `json:"textEditText,omitempty"`
	AdditionalTextEdits []TextEdit              `json:"additionalTextEdits"`
	Raw                 json.RawMessage         `json:"-"`
}

// IsDeprecated reports whether this item is marked deprecated via either the
// legacy deprecated flag or LSP 3.15+ CompletionItemTag.Deprecated (1).
func (it Completion) IsDeprecated() bool {
	return it.Deprecated || slices.Contains(it.Tags, 1)
}

// EffectiveDetail returns Detail when present, falling back to LSP 3.17
// labelDetails (detail / description) so servers like gopls, rust-analyzer,
// pyright, and typescript-language-server surface type and module hints.
func (it Completion) EffectiveDetail() string {
	if s := strings.TrimSpace(it.Detail); s != "" {
		return s
	}
	if it.LabelDetails == nil {
		return ""
	}
	d := strings.TrimSpace(it.LabelDetails.Detail)
	desc := strings.TrimSpace(it.LabelDetails.Description)
	switch {
	case d != "" && desc != "":
		return d + " · " + desc
	case d != "":
		return d
	default:
		return desc
	}
}

type CompletionList struct {
	IsIncomplete bool         `json:"isIncomplete"`
	Items        []Completion `json:"items"`
}
type WorkspaceEdit struct {
	Changes         map[string][]TextEdit `json:"changes"`
	DocumentChanges []struct {
		TextDocument struct {
			URI     string `json:"uri"`
			Version *int   `json:"version"`
		} `json:"textDocument"`
		Edits []TextEdit `json:"edits"`
		Kind  string     `json:"kind"`
	} `json:"documentChanges"`
}

type Command struct {
	Title     string `json:"title"`
	Command   string `json:"command"`
	Arguments []any  `json:"arguments,omitempty"`
}

type CodeAction struct {
	Title       string          `json:"title"`
	Kind        string          `json:"kind,omitempty"`
	IsPreferred bool            `json:"isPreferred,omitempty"`
	Edit        *WorkspaceEdit  `json:"edit,omitempty"`
	Command     *Command        `json:"command,omitempty"`
	Data        json.RawMessage `json:"data,omitempty"`
}

type DocumentSymbol struct {
	Name           string           `json:"name"`
	Detail         string           `json:"detail,omitempty"`
	Kind           int              `json:"kind"`
	Range          Range            `json:"range"`
	SelectionRange Range            `json:"selectionRange"`
	Children       []DocumentSymbol `json:"children,omitempty"`
}

type FlatSymbol struct {
	Name      string
	Detail    string
	Container string
	Kind      int
	Range     Range
}

func SymbolKindName(kind int) string {
	names := [...]string{
		"", "File", "Module", "Namespace", "Package", "Class", "Method", "Property",
		"Field", "Constructor", "Enum", "Interface", "Function", "Variable", "Constant",
		"String", "Number", "Boolean", "Array", "Object", "Key", "Null", "EnumMember",
		"Struct", "Event", "Operator", "TypeParameter",
	}
	if kind > 0 && kind < len(names) {
		return names[kind]
	}
	return "Symbol"
}

func URI(path string) string {
	return URIForOS(path, runtime.GOOS)
}

// URIForOS encodes a filesystem path as a file:// URI using the path semantics
// of goos (RFC 8089 Windows drive/UNC paths when goos == "windows", POSIX paths
// otherwise, preserving literal backslashes on POSIX).
func URIForOS(path, goos string) string {
	if goos == "" {
		goos = runtime.GOOS
	}
	if goos == "windows" {
		slashed := strings.ReplaceAll(path, `\`, "/")
		if strings.HasPrefix(slashed, "//") {
			rest := strings.TrimPrefix(slashed, "//")
			host, tail, hasTail := strings.Cut(rest, "/")
			if host != "" {
				p := "/"
				if hasTail {
					p += tail
				}
				return (&url.URL{Scheme: "file", Host: host, Path: p}).String()
			}
		}
		if len(slashed) >= 2 && isASCIILetter(slashed[0]) && slashed[1] == ':' {
			slashed = "/" + slashed
		}
		return (&url.URL{Scheme: "file", Path: slashed}).String()
	}
	return (&url.URL{Scheme: "file", Path: path}).String()
}

func Path(uri string) string {
	return PathForOS(uri, runtime.GOOS)
}

// PathForOS decodes a file:// URI into a filesystem path using the path
// semantics of goos.
func PathForOS(uri, goos string) string {
	if goos == "" {
		goos = runtime.GOOS
	}
	u, e := url.Parse(uri)
	if e != nil || !strings.EqualFold(u.Scheme, "file") {
		return ""
	}
	if goos == "windows" {
		if u.Host != "" && !strings.EqualFold(u.Host, "localhost") {
			return `\\` + u.Host + strings.ReplaceAll(u.Path, "/", `\`)
		}
		p := u.Path
		if len(p) >= 3 && p[0] == '/' && isASCIILetter(p[1]) && p[2] == ':' {
			p = p[1:]
		}
		return strings.ReplaceAll(p, "/", `\`)
	}
	if u.Host != "" && u.Host != "localhost" {
		return ""
	}
	return u.Path
}

func baseForOS(p, goos string) string {
	if goos == "" {
		goos = runtime.GOOS
	}
	if goos == "windows" {
		p = strings.ReplaceAll(p, `\`, "/")
	}
	return stdpath.Base(p)
}

func isASCIILetter(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z')
}
func At(b *text.Buffer, p int) Position     { r, c := b.LSPPosition(p); return Position{r, c} }
func Offset(b *text.Buffer, p Position) int { return b.LSPOffset(p.Line, p.Character) }
func Edits(b *text.Buffer, edits []TextEdit) ([]text.Edit, error) {
	out := make([]text.Edit, 0, len(edits))
	lineCount := b.LineCount()
	for _, e := range edits {
		a, err := lspEditOffset(b, lineCount, e.Range.Start)
		if err != nil {
			return nil, err
		}
		z, err := lspEditOffset(b, lineCount, e.Range.End)
		if err != nil {
			return nil, err
		}
		if z < a {
			return nil, errors.New("server returned a reversed edit range")
		}
		out = append(out, text.Edit{Start: a, End: z, Text: e.NewText})
	}
	return out, nil
}

// lspEditOffset converts an LSP UTF-16 Position into a buffer byte offset.
// Per LSP 3.17, a character offset past the end of a line clamps to line end,
// and (lineCount, 0) maps to EOF; negative coordinates, out-of-range lines,
// and offsets inside a UTF-16 surrogate pair remain rejected.
func lspEditOffset(b *text.Buffer, lineCount int, pos Position) (int, error) {
	if pos.Line < 0 || pos.Character < 0 || pos.Line > lineCount {
		return 0, errors.New("server returned an invalid edit range")
	}
	if pos.Line == lineCount {
		if pos.Character != 0 {
			return 0, errors.New("server returned an invalid edit range")
		}
		return b.Len(), nil
	}
	lineU16 := utf16Len(b.Line(pos.Line))
	if pos.Character >= lineU16 {
		return b.LineEnd(pos.Line), nil
	}
	off := Offset(b, pos)
	if At(b, off) != pos {
		return 0, errors.New("server returned an edit inside a surrogate or outside a line")
	}
	return off, nil
}

// Changes describes the buffer's last transaction as sequential LSP changes.
// Edits are sent left to right: the text before each edit already matches the
// new buffer, and the removed text gives the end of the replaced range.
func Changes(b *text.Buffer) ([]ContentChange, bool) {
	if len(b.LastEdits) == 0 || len(b.LastRemoved) != len(b.LastEdits) {
		return nil, false
	}
	changes := make([]ContentChange, len(b.LastEdits))
	delta := 0
	for i, e := range b.LastEdits {
		start := At(b, e.Start+delta)
		end := start
		removed := b.LastRemoved[i]
		if n := strings.LastIndexByte(removed, '\n'); n >= 0 {
			end = Position{start.Line + strings.Count(removed, "\n"), utf16Len(removed[n+1:])}
		} else {
			end.Character += utf16Len(removed)
		}
		changes[i] = ContentChange{Range: &Range{start, end}, Text: e.Text}
		delta += len(e.Text) - (e.End - e.Start)
	}
	return changes, true
}
func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		n++
		if r > 0xffff {
			n++
		}
	}
	return n
}

type transport struct {
	io.ReadCloser
	writer io.WriteCloser
	once   sync.Once
}

func (t *transport) Write(p []byte) (int, error) { return t.writer.Write(p) }
func (t *transport) Close() error {
	t.once.Do(func() { _ = t.writer.Close(); _ = t.ReadCloser.Close() })
	return nil
}

var ErrBusy = errors.New("language server queue is busy")

type job struct {
	ctx        context.Context
	changePath string
	method     string
	params     any
	callback   func(json.RawMessage, error)
}
type versionedDocument struct {
	URI     string `json:"uri"`
	Version int    `json:"version"`
}
type didChangeParams struct {
	TextDocument   versionedDocument `json:"textDocument"`
	ContentChanges []ContentChange   `json:"contentChanges"`
}

// syncedBuffer is the buffer state the server last received for a path.
type syncedBuffer struct {
	buffer  *text.Buffer
	version int
}

// TailBuffer retains up to max bytes of the most recent output written to it.
type TailBuffer struct {
	mu  sync.Mutex
	max int
	buf []byte
}

func NewTailBuffer(maxBytes int) *TailBuffer {
	if maxBytes <= 0 {
		maxBytes = 16 * 1024
	}
	return &TailBuffer{max: maxBytes}
}

func (b *TailBuffer) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(p) >= b.max {
		b.buf = append(b.buf[:0], p[len(p)-b.max:]...)
		return len(p), nil
	}
	if excess := len(b.buf) + len(p) - b.max; excess > 0 {
		copy(b.buf, b.buf[excess:])
		b.buf = b.buf[:len(b.buf)-excess]
	}
	b.buf = append(b.buf, p...)
	return len(p), nil
}

func (b *TailBuffer) String() string {
	if b == nil {
		return ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}

func lastNonEmptyLine(s string, maxChars int) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line != "" {
			if maxChars > 0 && len(line) > maxChars {
				return line[:maxChars] + "…"
			}
			return line
		}
	}
	return ""
}

type Client struct {
	conn               *jsonrpc2.Conn
	rw                 io.ReadWriteCloser
	cmd                *exec.Cmd
	stderr             *TailBuffer
	closeExtra         func()
	ctx                context.Context
	cancel             context.CancelFunc
	queueMu            sync.Mutex
	jobs               []job
	wake               chan struct{}
	active             chan struct{}
	requestID          uint64
	done               chan struct{}
	root               string
	targetOS           string
	settings           map[string]any
	Capabilities       map[string]json.RawMessage
	onDiagnostics      func(Diagnostics)
	onMessage          func(string)
	handlerMu          sync.RWMutex
	onInlayRefresh     func()
	onProgress         func()
	onCapabilityChange func()
	progressMu         sync.Mutex
	onProgressEvent    func(ProgressEvent)
	pendingProgress    []ProgressEvent
	progressDraining   bool
	watchedFiles       map[string][]FileSystemWatcher
	dynamicCompletion  map[string]completionProviderOptions
	docLangs           map[string]string
	progressTokens     map[string]string
	progressOrder      []string
	incremental        bool
	synced             map[string]syncedBuffer
	once               sync.Once
	failure            sync.Once
	writeTimeout       time.Duration
	resolvedPath       string
	resolvedSource     toolpath.Source
	resolvedDetail     string
	resolvedCmd        string
	usedFallback       bool
}

// StartOptions configures layered executable resolution for a local LSP server.
type StartOptions struct {
	Resolver      *toolpath.Resolver
	Trusted       bool
	PythonPath    string
	ExtraPaths    []string
	ToolOverrides map[string]string
}

// SetResolvedInfo records executable resolution metadata (used by Remote-SSH
// stream-backed clients as well as local clients).
func (c *Client) SetResolvedInfo(path string, source toolpath.Source, detail, cmd string, fallback bool) {
	if c == nil {
		return
	}
	c.handlerMu.Lock()
	c.resolvedPath = path
	c.resolvedSource = source
	c.resolvedDetail = detail
	c.resolvedCmd = cmd
	c.usedFallback = fallback
	c.handlerMu.Unlock()
}

// ResolvedPath returns the resolved binary path backing this LSP client.
func (c *Client) ResolvedPath() string {
	if c == nil {
		return ""
	}
	c.handlerMu.RLock()
	defer c.handlerMu.RUnlock()
	return c.resolvedPath
}

// ResolvedTag returns the resolution tier badge (e.g. "[project: .venv/bin]").
func (c *Client) ResolvedTag() string {
	if c == nil {
		return ""
	}
	c.handlerMu.RLock()
	defer c.handlerMu.RUnlock()
	if c.resolvedSource == "" {
		return ""
	}
	return (toolpath.Resolution{Source: c.resolvedSource, SourceDetail: c.resolvedDetail}).Tag()
}

// ResolvedCommand returns the command name that matched (may differ from primary when a fallback ran).
func (c *Client) ResolvedCommand() string {
	if c == nil {
		return ""
	}
	c.handlerMu.RLock()
	defer c.handlerMu.RUnlock()
	return c.resolvedCmd
}

// UsedFallback reports whether this client started via a fallback server candidate.
func (c *Client) UsedFallback() bool {
	if c == nil {
		return false
	}
	c.handlerMu.RLock()
	defer c.handlerMu.RUnlock()
	return c.usedFallback
}

// SetInlayRefreshHandler registers a callback invoked when the language server
// sends a workspace/inlayHint/refresh request.
func (c *Client) SetInlayRefreshHandler(fn func()) {
	if c == nil {
		return
	}
	c.handlerMu.Lock()
	c.onInlayRefresh = fn
	c.handlerMu.Unlock()
}

// TargetOS returns the OS path semantics used by this language server.
func (c *Client) TargetOS() string {
	if c != nil && c.targetOS != "" {
		return c.targetOS
	}
	return runtime.GOOS
}

// URI encodes path for this language server's operating system.
func (c *Client) URI(path string) string {
	return URIForOS(path, c.TargetOS())
}

// Path decodes a file:// URI returned by this language server.
func (c *Client) Path(uri string) string {
	return PathForOS(uri, c.TargetOS())
}

func (c *Client) cleanPath(path string) string {
	if c.TargetOS() != "windows" {
		return stdpath.Clean(path)
	}
	return filepath.Clean(path)
}

// SetProgressHandler registers a callback invoked whenever active LSP
// $/progress work-done state changes (begin/report/end).
func (c *Client) SetProgressHandler(fn func()) {
	if c == nil {
		return
	}
	c.handlerMu.Lock()
	c.onProgress = fn
	c.handlerMu.Unlock()
}

// SetCapabilityChangeHandler registers a callback invoked when dynamic
// textDocument/completion capabilities are registered or unregistered.
func (c *Client) SetCapabilityChangeHandler(fn func()) {
	if c == nil {
		return
	}
	c.handlerMu.Lock()
	c.onCapabilityChange = fn
	c.handlerMu.Unlock()
}

// ProgressStatus returns the most recent active work-done progress title
// reported by the server via $/progress, or "" when idle.
func (c *Client) ProgressStatus() string {
	if c == nil {
		return ""
	}
	c.handlerMu.RLock()
	defer c.handlerMu.RUnlock()
	for i := len(c.progressOrder) - 1; i >= 0; i-- {
		if title := strings.TrimSpace(c.progressTokens[c.progressOrder[i]]); title != "" {
			return title
		}
	}
	return ""
}

// RecentStderr returns up to the last 16 KiB of stderr written by a local or remote LSP process.
func (c *Client) RecentStderr() string {
	if c == nil || c.stderr == nil {
		return ""
	}
	return c.stderr.String()
}

func Start(parent context.Context, root string, s config.Server, onDiagnostics func(Diagnostics), onMessage func(string)) (*Client, error) {
	return StartWithOptions(parent, root, s, StartOptions{}, onDiagnostics, onMessage)
}

// StartWithOptions resolves s (including fallbacks) via opts.Resolver and
// launches the language server with enriched child PATH and optional server Env.
func StartWithOptions(parent context.Context, root string, s config.Server, opts StartOptions, onDiagnostics func(Diagnostics), onMessage func(string)) (*Client, error) {
	resolver := opts.Resolver
	if resolver == nil {
		resolver = toolpath.FromContext(parent)
	}
	primary, fallbacks := s.ToCandidates()
	res, err := resolver.Resolve(toolpath.ResolveRequest{
		Primary:           primary,
		Fallbacks:         fallbacks,
		WorkspaceRoot:     root,
		Trusted:           opts.Trusted,
		AllowProjectLocal: true,
		PythonPath:        opts.PythonPath,
		ExtraPaths:        opts.ExtraPaths,
		ToolOverrides:     opts.ToolOverrides,
	})
	if err != nil {
		return nil, err
	}

	chosen := s
	chosen.Command = res.Path
	chosen.Args = append([]string(nil), res.Args...)
	expanded, cacheDir, err := config.ExpandServerTemplates(root, chosen, "")
	if err != nil {
		return nil, err
	}
	if err := toolpath.ValidateBatchExec(expanded.Command, expanded.Args); err != nil {
		return nil, err
	}
	if cacheDir != "" {
		if err := os.MkdirAll(cacheDir, 0700); err != nil {
			return nil, fmt.Errorf("create LSP cache directory: %w", err)
		}
	}
	chosen = expanded
	ctx, cancel := context.WithCancel(parent)
	cmd := exec.CommandContext(ctx, chosen.Command, chosen.Args...)
	cmd.Dir = root
	cmd.Env = toolpath.ApplyEnv(os.Environ(), res.EnvPATH, resolver.ClientEnv(), chosen.Env)
	in, e := cmd.StdinPipe()
	if e != nil {
		cancel()
		return nil, e
	}
	out, e := cmd.StdoutPipe()
	if e != nil {
		_ = in.Close()
		cancel()
		return nil, e
	}
	stderr := NewTailBuffer(16 * 1024)
	cmd.Stderr = stderr
	if e = cmd.Start(); e != nil {
		_ = in.Close()
		_ = out.Close()
		cancel()
		return nil, e
	}
	client, err := startClient(ctx, cancel, root, runtime.GOOS, chosen, cmd, stderr, &transport{ReadCloser: out, writer: in}, cmd.Wait, nil, true, onDiagnostics, onMessage)
	if err != nil {
		return nil, err
	}
	client.SetResolvedInfo(res.Path, res.Source, res.SourceDetail, res.Command, res.UsedFallback)
	return client, nil
}

// StartStream initializes an LSP client over an already-connected bidirectional
// byte stream (for example, a multiplexed stream to a remote SunBook server).
func StartStream(parent context.Context, root string, s config.Server, rw io.ReadWriteCloser, wait func() error, closeExtra func(), onDiagnostics func(Diagnostics), onMessage func(string)) (*Client, error) {
	return StartStreamWithStderr(parent, root, s, rw, nil, wait, closeExtra, onDiagnostics, onMessage)
}

// StartStreamWithStderr initializes a stream-backed LSP client while attaching
// a shared bounded stderr TailBuffer populated by remote stderr notifications.
func StartStreamWithStderr(parent context.Context, root string, s config.Server, rw io.ReadWriteCloser, stderr *TailBuffer, wait func() error, closeExtra func(), onDiagnostics func(Diagnostics), onMessage func(string)) (*Client, error) {
	return StartStreamWithOS(parent, root, runtime.GOOS, s, rw, stderr, wait, closeExtra, onDiagnostics, onMessage)
}

// StartStreamWithOS initializes a stream-backed LSP client targeting targetOS
// (for example, "linux" when a Windows client connects to a Remote-SSH Linux
// language server) so file:// URIs use the server's path conventions.
func StartStreamWithOS(parent context.Context, root, targetOS string, s config.Server, rw io.ReadWriteCloser, stderr *TailBuffer, wait func() error, closeExtra func(), onDiagnostics func(Diagnostics), onMessage func(string)) (*Client, error) {
	ctx, cancel := context.WithCancel(parent)
	return startClient(ctx, cancel, root, targetOS, s, nil, stderr, rw, wait, closeExtra, false, onDiagnostics, onMessage)
}

// testConnOpts allows white-box tests to attach jsonrpc2.ConnOpt hooks.
var testConnOpts []jsonrpc2.ConnOpt

func startClient(ctx context.Context, cancel context.CancelFunc, root, targetOS string, s config.Server, cmd *exec.Cmd, stderr *TailBuffer, rw io.ReadWriteCloser, wait func() error, closeExtra func(), localPID bool, onDiagnostics func(Diagnostics), onMessage func(string)) (*Client, error) {
	if targetOS == "" {
		targetOS = runtime.GOOS
	}
	c := &Client{rw: rw, ctx: ctx, cancel: cancel, cmd: cmd, stderr: stderr, closeExtra: closeExtra, root: root, targetOS: targetOS, settings: s.Settings, wake: make(chan struct{}, 1), active: make(chan struct{}, 8), done: make(chan struct{}), onDiagnostics: onDiagnostics, onMessage: onMessage}
	opts := make([]jsonrpc2.ConnOpt, 0, 1+len(testConnOpts))
	opts = append(opts, jsonrpc2.SetLogger(log.New(io.Discard, "", 0)))
	opts = append(opts, testConnOpts...)
	c.conn = jsonrpc2.NewConn(ctx, jsonrpc2.NewBufferedStream(rw, jsonrpc2.VSCodeObjectCodec{}), clientRPCHandler{client: c, async: jsonrpc2.AsyncHandler(c)}, opts...)
	go func() {
		var err error
		if wait != nil {
			err = wait()
		} else {
			<-c.conn.DisconnectNotify()
		}
		unexpected := ctx.Err() == nil
		cancel()
		close(c.done)
		c.closeTransport()
		if unexpected {
			if err != nil {
				onMessage(fmt.Sprintf("%s exited: %v", s.Command, err))
			} else {
				onMessage(fmt.Sprintf("%s exited", s.Command))
			}
		}
	}()
	initTimeout := 15 * time.Second
	if s.InitTimeoutSec > 0 {
		sec := s.InitTimeoutSec
		if sec < 5 {
			sec = 5
		}
		if sec > 120 {
			sec = 120
		}
		initTimeout = time.Duration(sec) * time.Second
	}
	initCtx, initCancel := context.WithTimeout(ctx, initTimeout)
	defer initCancel()
	var result struct {
		Capabilities map[string]json.RawMessage `json:"capabilities"`
	}
	var processID any
	if localPID {
		processID = os.Getpid()
	}
	params := map[string]any{"processId": processID, "rootUri": c.URI(root), "clientInfo": map[string]any{"name": "SunBook", "version": "0.1.0"}, "workspaceFolders": []map[string]any{{"uri": c.URI(root), "name": baseForOS(root, c.targetOS)}}, "capabilities": map[string]any{
		"general":   map[string]any{"positionEncodings": []string{"utf-16"}},
		"window":    map[string]any{"workDoneProgress": true},
		"workspace": map[string]any{"configuration": true, "workspaceFolders": true, "workspaceEdit": map[string]any{"documentChanges": true, "resourceOperations": []string{}}, "symbol": map[string]any{"dynamicRegistration": false}, "inlayHint": map[string]any{"refreshSupport": true}, "didChangeWatchedFiles": map[string]any{"dynamicRegistration": true}},
		"textDocument": map[string]any{
			"synchronization": map[string]any{"didSave": true},
			"completion": map[string]any{
				"dynamicRegistration": true,
				"contextSupport":      true,
				"completionItem": map[string]any{
					"snippetSupport":       true,
					"insertReplaceSupport": true,
					"preselectSupport":     true,
					"deprecatedSupport":    true,
					"tagSupport":           map[string]any{"valueSet": []int{1}},
					"labelDetailsSupport":  true,
					"documentationFormat":  []string{"markdown", "plaintext"},
					"resolveSupport":       map[string]any{"properties": []string{"documentation", "detail", "additionalTextEdits"}},
				},
				"completionItemKind": map[string]any{
					"valueSet": []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25},
				},
				"completionList": map[string]any{
					"itemDefaults": []string{"editRange", "insertTextFormat", "data"},
				},
			},
			"hover":             map[string]any{"contentFormat": []string{"markdown", "plaintext"}},
			"inlayHint":         map[string]any{"dynamicRegistration": false},
			"documentHighlight": map[string]any{"dynamicRegistration": false},
			"definition":        map[string]any{"linkSupport": true},
			"implementation":    map[string]any{"linkSupport": true},
			"typeDefinition":    map[string]any{"linkSupport": true},
			"signatureHelp": map[string]any{
				"signatureInformation": map[string]any{
					"documentationFormat":    []string{"markdown", "plaintext"},
					"parameterInformation":   map[string]any{"labelOffsetSupport": true},
					"activeParameterSupport": true,
				},
			},
			"publishDiagnostics": map[string]any{"versionSupport": true},
			"codeAction": map[string]any{
				"codeActionLiteralSupport": map[string]any{
					"codeActionKind": map[string]any{
						"valueSet": []string{"", "quickfix", "refactor", "refactor.extract", "refactor.inline", "refactor.rewrite", "source", "source.organizeImports", "source.fixAll"},
					},
				},
				"isPreferredSupport": true,
				"resolveSupport":     map[string]any{"properties": []string{"edit"}},
			},
			"documentSymbol": map[string]any{"hierarchicalDocumentSymbolSupport": true},
		},
	}}
	if s.InitializationOptions != nil {
		params["initializationOptions"] = s.InitializationOptions
	}
	if e := c.conn.Call(initCtx, "initialize", params, &result); e != nil {
		c.Close()
		if hint := lastNonEmptyLine(c.RecentStderr(), 200); hint != "" {
			return nil, fmt.Errorf("initialize %s: %w (%s)", s.Command, e, hint)
		}
		return nil, fmt.Errorf("initialize %s: %w", s.Command, e)
	}
	c.Capabilities = result.Capabilities
	c.incremental = syncKind(c.Capabilities["textDocumentSync"]) == 2
	if raw := c.Capabilities["positionEncoding"]; len(raw) > 0 && string(raw) != "\"utf-16\"" {
		c.Close()
		return nil, errors.New("language server did not select UTF-16 positions")
	}
	if e := c.conn.Notify(ctx, "initialized", map[string]any{}); e != nil {
		c.Close()
		return nil, e
	}
	if len(s.Settings) > 0 {
		_ = c.conn.Notify(ctx, "workspace/didChangeConfiguration", map[string]any{"settings": s.Settings})
	}
	go c.loop()
	return c, nil
}

// textDocumentSync is either a TextDocumentSyncKind or an options object.
func syncKind(raw json.RawMessage) int {
	var kind int
	if json.Unmarshal(raw, &kind) == nil {
		return kind
	}
	var options struct {
		Change int `json:"change"`
	}
	_ = json.Unmarshal(raw, &options)
	return options.Change
}

// IsPermanentError reports whether err indicates a non-retryable LSP failure
// (such as unsupported method, invalid parameters, canceled context, or closed
// transport) rather than a transient error worth retrying with backoff.
func IsPermanentError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, jsonrpc2.ErrClosed) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrClosedPipe) {
		return true
	}
	var rpcErr *jsonrpc2.Error
	if errors.As(err, &rpcErr) {
		switch rpcErr.Code {
		case jsonrpc2.CodeParseError,
			jsonrpc2.CodeInvalidRequest,
			jsonrpc2.CodeMethodNotFound,
			jsonrpc2.CodeInvalidParams:
			return true
		}
	}
	return false
}

func (c *Client) Supports(key string) bool {
	if c == nil {
		return false
	}
	raw := c.Capabilities[key]
	if len(raw) > 0 && string(raw) != "false" && string(raw) != "null" {
		return true
	}
	if key == "completionProvider" {
		c.handlerMu.RLock()
		hasDyn := len(c.dynamicCompletion) > 0
		c.handlerMu.RUnlock()
		return hasDyn
	}
	return false
}

func (c *Client) SupportsCodeActionResolve() bool {
	raw := c.Capabilities["codeActionProvider"]
	if len(raw) == 0 || raw[0] != '{' {
		return false
	}
	var opts struct {
		ResolveProvider bool `json:"resolveProvider"`
	}
	return json.Unmarshal(raw, &opts) == nil && opts.ResolveProvider
}

// enqueue never waits on server IO. Only adjacent changes to one document are
// merged: a full-document change replaces the pending one and range changes
// are appended. Requests, saves and closes are ordering barriers.
func (c *Client) enqueue(j job) bool {
	c.queueMu.Lock()
	defer c.queueMu.Unlock()
	if c.ctx.Err() != nil {
		return false
	}
	n := len(c.jobs)
	merged := j.changePath != "" && n > 0 && c.jobs[n-1].changePath == j.changePath && mergeChanges(&c.jobs[n-1], j)
	if !merged {
		if n >= 1024 {
			return false
		}
		c.jobs = append(c.jobs, j)
	}
	select {
	case c.wake <- struct{}{}:
	default:
	}
	return true
}
func mergeChanges(pending *job, next job) bool {
	before, ok := pending.params.(*didChangeParams)
	after, ok2 := next.params.(*didChangeParams)
	if !ok || !ok2 {
		return false
	}
	if after.ContentChanges[0].Range == nil {
		*pending = next
		return true
	}
	if len(before.ContentChanges)+len(after.ContentChanges) > 1024 {
		return false
	}
	before.TextDocument.Version = after.TextDocument.Version
	before.ContentChanges = append(before.ContentChanges, after.ContentChanges...)
	return true
}
func (c *Client) nextJob() (job, bool) {
	c.queueMu.Lock()
	defer c.queueMu.Unlock()
	if len(c.jobs) == 0 {
		return job{}, false
	}
	j := c.jobs[0]
	c.jobs[0] = job{}
	c.jobs = c.jobs[1:]
	return j, true
}

// closeTransport closes the underlying transport stream so jsonrpc2's
// readMessages loop observes EOF/close and owns JSON-RPC teardown. Calling
// jsonrpc2.Conn.Close concurrently with readMessages can trigger a
// send-on-closed-channel panic in sourcegraph/jsonrpc2@v0.2.1 when a reply is
// in flight.
func (c *Client) closeTransport() {
	if c.rw != nil {
		_ = c.rw.Close()
		return
	}
	if c.conn != nil {
		_ = c.conn.Close()
	}
}

func (c *Client) fail(message string) {
	c.failure.Do(func() {
		c.cancel()
		c.progressMu.Lock()
		c.onProgressEvent = nil
		clear(c.pendingProgress)
		c.pendingProgress = nil
		c.progressMu.Unlock()
		c.closeTransport()
		if c.onMessage != nil {
			go c.onMessage(message + "; use Restart Language Servers")
		}
	})
}

// Context cancellation alone cannot interrupt a blocked stdio Write. Closing
// the transport prevents a non-reading server from retaining the dispatcher.
func (c *Client) guardWrite(ctx context.Context) func() bool {
	return context.AfterFunc(ctx, func() {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) && c.ctx.Err() == nil {
			c.fail("Language server transport stalled")
		}
	})
}
func (c *Client) writeContext() (context.Context, context.CancelFunc) {
	timeout := c.writeTimeout
	if timeout <= 0 {
		timeout = 8 * time.Second
	}
	return context.WithTimeout(c.ctx, timeout)
}
func (c *Client) loop() {
	defer func() {
		c.queueMu.Lock()
		clear(c.jobs)
		c.jobs = nil
		c.queueMu.Unlock()
	}()
	for {
		select {
		case <-c.ctx.Done():
			return
		case <-c.wake:
		}
		for {
			if c.ctx.Err() != nil {
				return
			}
			j, ok := c.nextJob()
			if !ok {
				break
			}
			if j.callback == nil {
				ctx, cancel := c.writeContext()
				stop := c.guardWrite(ctx)
				err := c.conn.Notify(ctx, j.method, j.params)
				stop()
				cancel()
				if err != nil && c.ctx.Err() == nil {
					c.fail(err.Error())
				}
				continue
			}
			if j.ctx.Err() != nil {
				j.callback(nil, j.ctx.Err())
				continue
			}
			select {
			case c.active <- struct{}{}:
			default:
				j.callback(nil, ErrBusy)
				continue
			}
			c.requestID++
			id := fmt.Sprintf("sunbook-%d", c.requestID)
			// User cancellation completes the callback immediately, but must not
			// close a healthy transport while a message is being written.
			writeCtx, finishWrite := c.writeContext()
			stop := c.guardWrite(writeCtx)
			waiter, err := c.conn.DispatchCall(writeCtx, j.method, j.params, jsonrpc2.PickID(jsonrpc2.ID{Str: id, IsString: true}))
			stop()
			finishWrite()
			if err != nil {
				<-c.active
				j.callback(nil, err)
				continue
			}
			go func() {
				defer func() { <-c.active }()
				var raw json.RawMessage
				err := waiter.Wait(j.ctx, &raw)
				if j.ctx.Err() != nil && c.ctx.Err() == nil {
					c.Notify("$/cancelRequest", map[string]string{"id": id})
				}
				j.callback(raw, err)
			}()
		}
	}
}
func (c *Client) Done() <-chan struct{} { return c.done }
func (c *Client) Notify(method string, p any) {
	if !c.enqueue(job{method: method, params: p}) && c.ctx.Err() == nil {
		c.fail("Language server notification queue overflow")
	}
}
func (c *Client) Request(parent context.Context, method string, p any, cb func(json.RawMessage, error)) {
	ctx, cancel := context.WithTimeout(parent, 8*time.Second)
	stopClient := context.AfterFunc(c.ctx, cancel)
	var once sync.Once
	done := make(chan struct{})
	wrapped := func(raw json.RawMessage, err error) {
		once.Do(func() { close(done); stopClient(); cancel(); cb(raw, err) })
	}
	go func() {
		select {
		case <-ctx.Done():
			wrapped(nil, ctx.Err())
		case <-done:
		}
	}()
	if !c.enqueue(job{ctx: ctx, method: method, params: p, callback: wrapped}) {
		err := error(ErrBusy)
		if c.ctx.Err() != nil {
			err = c.ctx.Err()
		}
		go wrapped(nil, err)
	}
}
func (c *Client) Open(path, lang, contents string, version int) {
	if path != "" {
		c.handlerMu.Lock()
		if c.docLangs == nil {
			c.docLangs = make(map[string]string)
		}
		c.docLangs[c.cleanPath(path)] = lang
		c.handlerMu.Unlock()
	}
	c.Notify("textDocument/didOpen", map[string]any{"textDocument": map[string]any{"uri": c.URI(path), "languageId": lang, "version": version, "text": contents}})
}
func (c *Client) Change(path, contents string, version int) {
	c.change(path, version, []ContentChange{{Text: contents}})
}
func (c *Client) change(path string, version int, changes []ContentChange) {
	params := &didChangeParams{TextDocument: versionedDocument{URI: c.URI(path), Version: version}, ContentChanges: changes}
	if !c.enqueue(job{method: "textDocument/didChange", changePath: path, params: params}) && c.ctx.Err() == nil {
		c.fail("Language server change queue overflow")
	}
}

// OpenBuffer, SyncBuffer and CloseDocument track what the server has seen, so
// a single edit to that same buffer can be sent as ranges. Anything else, such
// as a reloaded buffer or a skipped version, falls back to the full text.
func (c *Client) OpenBuffer(path, lang string, b *text.Buffer) {
	c.track(path, b)
	c.Open(path, lang, b.String(), b.Version)
}
func (c *Client) SyncBuffer(path string, b *text.Buffer) {
	previous := c.track(path, b)
	if previous.buffer == b && b.Version == previous.version {
		// Unchanged; servers reject a repeated version.
		return
	}
	if c.incremental && previous.buffer == b && b.Version == previous.version+1 {
		if changes, ok := Changes(b); ok {
			c.change(path, b.Version, changes)
			return
		}
	}
	c.Change(path, b.String(), b.Version)
}
func (c *Client) CloseDocument(path string) {
	c.queueMu.Lock()
	delete(c.synced, path)
	c.queueMu.Unlock()
	if path != "" {
		c.handlerMu.Lock()
		delete(c.docLangs, c.cleanPath(path))
		c.handlerMu.Unlock()
	}
	c.Notify("textDocument/didClose", map[string]any{"textDocument": map[string]string{"uri": c.URI(path)}})
}
func (c *Client) track(path string, b *text.Buffer) syncedBuffer {
	c.queueMu.Lock()
	defer c.queueMu.Unlock()
	if c.synced == nil {
		c.synced = map[string]syncedBuffer{}
	}
	previous := c.synced[path]
	c.synced[path] = syncedBuffer{b, b.Version}
	return previous
}
func (c *Client) Close() {
	c.once.Do(func() {
		if c.conn != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
			stop := context.AfterFunc(ctx, func() { c.closeTransport() })
			_ = c.conn.Call(ctx, "shutdown", nil, nil)
			_ = c.conn.Notify(ctx, "exit", nil)
			stop()
			cancel()
		}
		c.cancel()
		c.progressMu.Lock()
		c.onProgressEvent = nil
		clear(c.pendingProgress)
		c.pendingProgress = nil
		c.progressMu.Unlock()
		c.closeTransport()
		if c.closeExtra != nil {
			c.closeExtra()
		}
		if c.cmd != nil && c.cmd.Process != nil {
			select {
			case <-c.done:
			case <-time.After(300 * time.Millisecond):
				_ = c.cmd.Process.Kill()
				select {
				case <-c.done:
				case <-time.After(200 * time.Millisecond):
				}
			}
		}
	})
}

func (c *Client) Handle(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) {
	var result any
	var rpcErr *jsonrpc2.Error
	switch req.Method {
	case "textDocument/publishDiagnostics":
		var d Diagnostics
		if req.Params != nil && json.Unmarshal(*req.Params, &d) == nil {
			c.onDiagnostics(d)
		}
	case "window/logMessage", "window/showMessage":
		var p struct {
			Message string `json:"message"`
		}
		if req.Params != nil && json.Unmarshal(*req.Params, &p) == nil {
			c.onMessage(p.Message)
		}
	case "workspace/configuration":
		var p struct {
			Items []struct {
				Section string `json:"section"`
			} `json:"items"`
		}
		if req.Params != nil {
			_ = json.Unmarshal(*req.Params, &p)
		}
		items := make([]any, len(p.Items))
		for i, item := range p.Items {
			var v any = c.settings
			for _, part := range strings.Split(item.Section, ".") {
				if part == "" {
					continue
				}
				m, ok := v.(map[string]any)
				if !ok {
					v = nil
					break
				}
				v = m[part]
			}
			items[i] = v
		}
		result = items
	case "workspace/workspaceFolders":
		result = []map[string]string{{"uri": c.URI(c.root), "name": baseForOS(c.root, c.targetOS)}}
	case "window/workDoneProgress/create":
	case "$/progress":
		if req.Params != nil {
			c.handleProgress(*req.Params)
		}
	case "workspace/inlayHint/refresh":
		c.handlerMu.RLock()
		fn := c.onInlayRefresh
		c.handlerMu.RUnlock()
		if fn != nil {
			fn()
		}
	case "client/registerCapability":
		if req.Params != nil {
			c.registerCapability(*req.Params)
		}
	case "client/unregisterCapability":
		if req.Params != nil {
			c.unregisterCapability(*req.Params)
		}
	case "workspace/applyEdit":
		result = map[string]any{"applied": false, "failureReason": "server initiated edits are not supported; use Rename or Format"}
	default:
		if !req.Notif {
			rpcErr = &jsonrpc2.Error{Code: jsonrpc2.CodeMethodNotFound, Message: "unsupported method: " + req.Method}
		}
	}
	if !req.Notif {
		if rpcErr != nil {
			_ = conn.ReplyWithError(ctx, req.ID, rpcErr)
		} else {
			_ = conn.Reply(ctx, req.ID, result)
		}
	}
}

type completionItemDefaults struct {
	EditRange        json.RawMessage `json:"editRange,omitempty"`
	InsertTextFormat int             `json:"insertTextFormat,omitempty"`
	Data             json.RawMessage `json:"data,omitempty"`
}

func parseDefaultEditRange(raw json.RawMessage) (rng, ins, rep *Range) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" || trimmed[0] != '{' {
		return nil, nil, nil
	}
	var insRep struct {
		Insert  *Range `json:"insert"`
		Replace *Range `json:"replace"`
	}
	if json.Unmarshal(trimmed, &insRep) == nil && (insRep.Insert != nil || insRep.Replace != nil) {
		return nil, insRep.Insert, insRep.Replace
	}
	var single struct {
		Start *Position `json:"start"`
		End   *Position `json:"end"`
	}
	if json.Unmarshal(trimmed, &single) == nil && single.Start != nil && single.End != nil {
		r := Range{Start: *single.Start, End: *single.End}
		return &r, nil, nil
	}
	return nil, nil, nil
}

func cloneRangePtr(r *Range) *Range {
	if r == nil {
		return nil
	}
	cp := *r
	return &cp
}

// normalizeJSONRaw returns a trimmed copy of raw, or nil when raw is empty or JSON null.
func normalizeJSONRaw(raw json.RawMessage) json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return nil
	}
	return append(json.RawMessage(nil), trimmed...)
}

// mergeRawJSONField injects key=val into a JSON object raw message when key is
// absent or null, preserving all other (including server-specific unknown) keys.
func mergeRawJSONField(raw json.RawMessage, key string, val json.RawMessage) json.RawMessage {
	trimmedRaw := bytes.TrimSpace(raw)
	trimmedVal := bytes.TrimSpace(val)
	if len(trimmedRaw) == 0 || trimmedRaw[0] != '{' || len(trimmedVal) == 0 || string(trimmedVal) == "null" {
		return raw
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmedRaw, &obj); err != nil || obj == nil {
		return raw
	}
	if existing, ok := obj[key]; ok {
		et := bytes.TrimSpace(existing)
		if len(et) > 0 && string(et) != "null" {
			return raw
		}
	}
	obj[key] = append(json.RawMessage(nil), trimmedVal...)
	merged, err := json.Marshal(obj)
	if err != nil {
		return raw
	}
	return merged
}

func ParseCompletionList(raw json.RawMessage) (CompletionList, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return CompletionList{}, nil
	}
	decodeItems := func(rawItems []json.RawMessage, defaults *completionItemDefaults) ([]Completion, error) {
		var defRange, defInsert, defReplace *Range
		if defaults != nil && len(defaults.EditRange) > 0 {
			defRange, defInsert, defReplace = parseDefaultEditRange(defaults.EditRange)
		}
		items := make([]Completion, 0, len(rawItems))
		for _, ri := range rawItems {
			var it Completion
			if err := json.Unmarshal(ri, &it); err != nil {
				return nil, err
			}
			it.Raw = append(json.RawMessage(nil), ri...)
			it.Data = normalizeJSONRaw(it.Data)
			if len(it.RawDocumentation) > 0 {
				it.Documentation = parseDocumentation(it.RawDocumentation)
			}
			if it.IsDeprecated() {
				it.Deprecated = true
			}
			if defaults != nil {
				if it.InsertTextFormat == 0 && defaults.InsertTextFormat != 0 {
					it.InsertTextFormat = defaults.InsertTextFormat
				}
				if len(it.Data) == 0 {
					if defData := normalizeJSONRaw(defaults.Data); len(defData) > 0 {
						it.Data = defData
						it.Raw = mergeRawJSONField(it.Raw, "data", it.Data)
					}
				}
				if it.TextEdit == nil && (defRange != nil || defInsert != nil || defReplace != nil) {
					// Per LSP 3.17, itemDefaults.editRange uses textEditText and falls back
					// directly to label (never insertText).
					newText := it.TextEditText
					if newText == "" {
						newText = it.Label
					}
					it.TextEdit = &CompletionTextEdit{
						Range:   cloneRangePtr(defRange),
						Insert:  cloneRangePtr(defInsert),
						Replace: cloneRangePtr(defReplace),
						NewText: newText,
					}
				}
			}
			items = append(items, it)
		}
		return items, nil
	}
	if trimmed[0] == '[' {
		var rawItems []json.RawMessage
		if err := json.Unmarshal(trimmed, &rawItems); err != nil {
			return CompletionList{}, err
		}
		items, err := decodeItems(rawItems, nil)
		return CompletionList{Items: items}, err
	}
	var envelope struct {
		IsIncomplete bool                    `json:"isIncomplete"`
		ItemDefaults *completionItemDefaults `json:"itemDefaults,omitempty"`
		Items        []json.RawMessage       `json:"items"`
	}
	if err := json.Unmarshal(trimmed, &envelope); err != nil {
		return CompletionList{}, err
	}
	items, err := decodeItems(envelope.Items, envelope.ItemDefaults)
	return CompletionList{IsIncomplete: envelope.IsIncomplete, Items: items}, err
}

func (c *Client) handleProgress(params json.RawMessage) {
	var p struct {
		Token json.RawMessage `json:"token"`
		Value struct {
			Kind    string `json:"kind"`
			Title   string `json:"title"`
			Message string `json:"message"`
		} `json:"value"`
	}
	if len(params) == 0 || json.Unmarshal(params, &p) != nil {
		return
	}
	token := strings.TrimSpace(string(p.Token))
	if token == "" || token == "null" {
		return
	}
	changed := false
	var cb func()
	c.handlerMu.Lock()
	switch p.Value.Kind {
	case "begin":
		if c.progressTokens == nil {
			c.progressTokens = make(map[string]string)
		}
		title := strings.TrimSpace(p.Value.Title)
		if title == "" {
			title = "indexing"
		}
		if _, exists := c.progressTokens[token]; !exists {
			c.progressOrder = append(c.progressOrder, token)
		}
		if c.progressTokens[token] != title {
			c.progressTokens[token] = title
			changed = true
		}
	case "report":
		if c.progressTokens != nil {
			if _, exists := c.progressTokens[token]; exists {
				if msg := strings.TrimSpace(p.Value.Message); msg != "" && c.progressTokens[token] == "indexing" {
					c.progressTokens[token] = msg
					changed = true
				}
			}
		}
	case "end":
		if _, exists := c.progressTokens[token]; exists {
			delete(c.progressTokens, token)
			for i, t := range c.progressOrder {
				if t == token {
					c.progressOrder = append(c.progressOrder[:i], c.progressOrder[i+1:]...)
					break
				}
			}
			changed = true
		}
	}
	cb = c.onProgress
	c.handlerMu.Unlock()
	if changed && cb != nil {
		cb()
	}
	if ev, ok := ParseProgressEvent(params); ok {
		c.enqueueProgress(ev)
	}
}
func ParseCompletion(raw json.RawMessage) ([]Completion, error) {
	list, err := ParseCompletionList(raw)
	return list.Items, err
}
func ParseLocations(raw json.RawMessage) ([]Location, error) {
	if string(raw) == "null" || len(raw) == 0 {
		return nil, nil
	}
	var list []Location
	if raw[0] == '[' {
		if e := json.Unmarshal(raw, &list); e != nil {
			return nil, e
		}
	} else {
		var loc Location
		if e := json.Unmarshal(raw, &loc); e != nil {
			return nil, e
		}
		list = []Location{loc}
	}
	for i, l := range list {
		if l.URI == "" {
			list[i].URI = l.TargetURI
			if l.TargetSelectionRange != (Range{}) {
				list[i].Range = l.TargetSelectionRange
			} else {
				list[i].Range = l.TargetRange
			}
		}
	}
	return list, nil
}

const maxPendingProgressEvents = 256

type clientRPCHandler struct {
	client *Client
	async  jsonrpc2.Handler
}

// Handle preserves wire order for non-blocking $/progress notifications (even
// during initialization before SetProgressHandler is registered) while keeping
// all other JSON-RPC requests/notifications asynchronous.
func (h clientRPCHandler) Handle(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) {
	if req.Notif && req.Method == "$/progress" {
		if req.Params != nil {
			h.client.handleProgress(*req.Params)
		}
		return
	}
	h.async.Handle(ctx, conn, req)
}

func (c *Client) enqueueProgress(ev ProgressEvent) {
	c.progressMu.Lock()
	if c.ctx.Err() != nil {
		c.progressMu.Unlock()
		return
	}
	switch ev.Kind {
	case "report":
		// Coalesce consecutive pending reports for the same token in place so
		// rapid progress chatter cannot crowd out other tokens' end events.
		merged := false
		for i := len(c.pendingProgress) - 1; i >= 0; i-- {
			if c.pendingProgress[i].Token != ev.Token {
				continue
			}
			if c.pendingProgress[i].Kind == "report" {
				if ev.Message != "" {
					c.pendingProgress[i].Message = ev.Message
				}
				if ev.Percentage != nil {
					c.pendingProgress[i].Percentage = ev.Percentage
				}
				merged = true
			}
			break
		}
		if merged {
			startDrain := c.onProgressEvent != nil && !c.progressDraining
			if startDrain {
				c.progressDraining = true
			}
			c.progressMu.Unlock()
			if startDrain {
				go c.drainProgress()
			}
			return
		}
	case "end":
		// Drop superseded pending reports for this token since end finishes it.
		lastEnd := -1
		for i := len(c.pendingProgress) - 1; i >= 0; i-- {
			if c.pendingProgress[i].Token == ev.Token && c.pendingProgress[i].Kind == "end" {
				lastEnd = i
				break
			}
		}
		out := c.pendingProgress[:0]
		for i, item := range c.pendingProgress {
			if i > lastEnd && item.Token == ev.Token && item.Kind == "report" {
				continue
			}
			out = append(out, item)
		}
		clear(c.pendingProgress[len(out):])
		c.pendingProgress = out
	}

	if len(c.pendingProgress) < maxPendingProgressEvents {
		c.pendingProgress = append(c.pendingProgress, ev)
	} else {
		// Evict oldest report first, then oldest begin; never evict an end event
		// so completed tasks never remain stuck in the UI.
		evictIdx := -1
		for i, item := range c.pendingProgress {
			if item.Kind == "report" {
				evictIdx = i
				break
			}
		}
		if evictIdx < 0 {
			for i, item := range c.pendingProgress {
				if item.Kind == "begin" {
					evictIdx = i
					break
				}
			}
		}
		if evictIdx >= 0 {
			copy(c.pendingProgress[evictIdx:], c.pendingProgress[evictIdx+1:])
			c.pendingProgress[len(c.pendingProgress)-1] = ev
		} else if ev.Kind == "end" && len(c.pendingProgress) < maxPendingProgressEvents*16 {
			c.pendingProgress = append(c.pendingProgress, ev)
		}
	}
	startDrain := c.onProgressEvent != nil && !c.progressDraining
	if startDrain {
		c.progressDraining = true
	}
	c.progressMu.Unlock()
	if startDrain {
		go c.drainProgress()
	}
}

func (c *Client) drainProgress() {
	for {
		c.progressMu.Lock()
		if c.onProgressEvent == nil || len(c.pendingProgress) == 0 || c.ctx.Err() != nil {
			c.progressDraining = false
			if c.ctx.Err() != nil {
				clear(c.pendingProgress)
				c.pendingProgress = nil
			}
			c.progressMu.Unlock()
			return
		}
		ev := c.pendingProgress[0]
		c.pendingProgress[0] = ProgressEvent{}
		c.pendingProgress = c.pendingProgress[1:]
		if len(c.pendingProgress) == 0 {
			c.pendingProgress = nil
		}
		fn := c.onProgressEvent
		c.progressMu.Unlock()
		fn(ev)
	}
}

// SetProgressEventHandler registers a callback invoked on LSP $/progress notifications.
// Any $/progress notifications received during initialization before a handler
// was attached are replayed in strict FIFO arrival order.
func (c *Client) SetProgressEventHandler(fn func(ProgressEvent)) {
	if c == nil {
		return
	}
	c.progressMu.Lock()
	c.onProgressEvent = fn
	startDrain := fn != nil && !c.progressDraining && len(c.pendingProgress) > 0
	if startDrain {
		c.progressDraining = true
	}
	c.progressMu.Unlock()
	if startDrain {
		go c.drainProgress()
	}
}

// ParseProgressEvent decodes an LSP $/progress notification payload, accepting
// both string and numeric progress tokens.
func ParseProgressEvent(raw json.RawMessage) (ProgressEvent, bool) {
	var p struct {
		Token json.RawMessage `json:"token"`
		Value struct {
			Kind       string `json:"kind"`
			Title      string `json:"title"`
			Message    string `json:"message"`
			Percentage *int   `json:"percentage"`
		} `json:"value"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return ProgressEvent{}, false
	}
	if p.Value.Kind != "begin" && p.Value.Kind != "report" && p.Value.Kind != "end" {
		return ProgressEvent{}, false
	}
	tok := strings.TrimSpace(string(p.Token))
	if tok == "" || tok == "null" {
		return ProgressEvent{}, false
	}
	if tok[0] == '"' {
		var s string
		if err := json.Unmarshal(p.Token, &s); err == nil {
			tok = s
		}
	}
	return ProgressEvent{
		Token:      tok,
		Kind:       p.Value.Kind,
		Title:      p.Value.Title,
		Message:    p.Value.Message,
		Percentage: p.Value.Percentage,
	}, true
}

func ParseCodeActions(raw json.RawMessage) ([]CodeAction, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, err
	}
	out := make([]CodeAction, 0, len(items))
	for _, entry := range items {
		// In LSP, a Command has a string "command" field, whereas a CodeAction
		// has an object "command" field (or none).
		var probe struct {
			Title   string          `json:"title"`
			Command json.RawMessage `json:"command"`
		}
		if err := json.Unmarshal(entry, &probe); err != nil {
			return nil, err
		}
		if len(probe.Command) > 0 && probe.Command[0] == '"' {
			var cmd Command
			if err := json.Unmarshal(entry, &cmd); err != nil {
				return nil, err
			}
			out = append(out, CodeAction{Title: cmd.Title, Command: &cmd})
			continue
		}
		var action CodeAction
		if err := json.Unmarshal(entry, &action); err != nil {
			return nil, err
		}
		out = append(out, action)
	}
	return out, nil
}

func ParseDocumentSymbols(raw json.RawMessage) ([]FlatSymbol, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, nil
	}
	// Distinguish hierarchical DocumentSymbol (has selectionRange) from flat SymbolInformation (has location).
	var probe struct {
		Location *Location `json:"location"`
	}
	if err := json.Unmarshal(items[0], &probe); err == nil && probe.Location != nil {
		var infos []struct {
			Name          string   `json:"name"`
			Kind          int      `json:"kind"`
			ContainerName string   `json:"containerName"`
			Location      Location `json:"location"`
		}
		if err := json.Unmarshal(raw, &infos); err != nil {
			return nil, err
		}
		out := make([]FlatSymbol, 0, len(infos))
		for _, info := range infos {
			out = append(out, FlatSymbol{
				Name:      info.Name,
				Container: info.ContainerName,
				Kind:      info.Kind,
				Range:     info.Location.Range,
			})
		}
		return out, nil
	}
	var tree []DocumentSymbol
	if err := json.Unmarshal(raw, &tree); err != nil {
		return nil, err
	}
	var out []FlatSymbol
	var walk func(nodes []DocumentSymbol, container string)
	walk = func(nodes []DocumentSymbol, container string) {
		for _, n := range nodes {
			r := n.SelectionRange
			if r == (Range{}) {
				r = n.Range
			}
			out = append(out, FlatSymbol{
				Name:      n.Name,
				Detail:    n.Detail,
				Container: container,
				Kind:      n.Kind,
				Range:     r,
			})
			next := n.Name
			if container != "" {
				next = container + "." + n.Name
			}
			if len(n.Children) > 0 {
				walk(n.Children, next)
			}
		}
	}
	walk(tree, "")
	return out, nil
}
