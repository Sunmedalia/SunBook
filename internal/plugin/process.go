package plugin

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"sunbook/internal/sysmetrics"
	"sunbook/internal/toolpath"
)

const MaxTerminalText = 256 * 1024
const MaxShellErrorBytes = 1024
const MaxInlineCompletionText = 8 * 1024
const MaxInlineCompletionLines = 32
const MaxInlineCompletionItems = 3
const MaxPopoverTabs = 8
const MaxPopoverTitleBytes = 120
const MaxPopoverTitleCols = 80
const MaxPopoverSubtitleBytes = 160
const MaxPopoverSubtitleCols = 120
const MaxPopoverFooterBytes = 160
const MaxPopoverFooterCols = 120
const MaxPopoverTabIDBytes = 64
const MaxPopoverTabIDCols = 64
const MaxPopoverTabTitleBytes = 96
const MaxPopoverTabTitleCols = 24
const MaxPopoverTextBytes = 256 * 1024
const MaxPopoverTotalTextBytes = 512 * 1024

type Position struct {
	Anchor int `json:"anchor"`
	Head   int `json:"head"`
}
type Document struct {
	Path       string     `json:"path"`
	Version    int        `json:"version"`
	Text       string     `json:"text"`
	Selections []Position `json:"selections"`
}
type TerminalInfo struct {
	ID             int    `json:"id"`
	Active         bool   `json:"active"`
	Exited         bool   `json:"exited"`
	Shell          string `json:"shell,omitempty"`
	Title          string `json:"title,omitempty"`
	Foreground     string `json:"foreground,omitempty"`
	Agent          string `json:"agent,omitempty"`
	AgentName      string `json:"agentName,omitempty"`
	BracketedPaste bool   `json:"bracketedPaste,omitempty"`
	AltScreen      bool   `json:"altScreen,omitempty"`
}
type InlineCompletionContext struct {
	Path        string `json:"path"`
	Language    string `json:"language"`
	Version     int    `json:"version"`
	Line        int    `json:"line"`
	Column      int    `json:"column"`
	Prefix      string `json:"prefix"`
	Suffix      string `json:"suffix"`
	TriggerKind string `json:"triggerKind"`
	RequestID   uint64 `json:"requestId"`
}

type WorkspaceContext struct {
	IsRemote   bool   `json:"isRemote"`
	Host       string `json:"host,omitempty"`
	OS         string `json:"os,omitempty"`
	Arch       string `json:"arch,omitempty"`
	Root       string `json:"root,omitempty"`
	Generation uint64 `json:"generation,omitempty"`
}

type Invocation struct {
	Command              string                   `json:"command"`
	Settings             map[string]any           `json:"settings,omitempty"`
	Workspace            *WorkspaceContext        `json:"workspace,omitempty"`
	Document             *Document                `json:"document,omitempty"`
	Terminals            []TerminalInfo           `json:"terminals,omitempty"`
	InlineCompletion     *InlineCompletionContext `json:"inlineCompletion,omitempty"`
	HostMetrics          *sysmetrics.Snapshot     `json:"hostMetrics,omitempty"`
	HostMetricsError     string                   `json:"hostMetricsError,omitempty"`
	NetworkProxy         string                   `json:"networkProxy,omitempty"`
	ManualRefresh        bool                     `json:"manualRefresh,omitempty"`
	statusBarPoll        bool
	inlineCompletionPoll bool
	popoverRefresh       bool
}
type Edit struct {
	Start int    `json:"start"`
	End   int    `json:"end"`
	Text  string `json:"text"`
}
type TerminalAction struct {
	TerminalID       int               `json:"terminalId,omitempty"`
	AgentTerminalIDs []int             `json:"agentTerminalIds,omitempty"`
	Text             string            `json:"text"`
	AgentText        string            `json:"agentText,omitempty"`
	ShellTexts       map[string]string `json:"shellTexts,omitempty"`
	ShellErrors      map[string]string `json:"shellErrors,omitempty"`
	Submit           bool              `json:"submit,omitempty"`
	Focus            bool              `json:"focus,omitempty"`
	BracketedPaste   *bool             `json:"bracketedPaste,omitempty"`
	ChooseTarget     bool              `json:"chooseTarget,omitempty"`
	StartIfNeeded    bool              `json:"startIfNeeded,omitempty"`
	TargetMode       string            `json:"targetMode,omitempty"`
}

func (t *TerminalAction) UnmarshalJSON(raw []byte) error {
	var fields struct {
		TerminalID       int               `json:"terminalId"`
		AgentTerminalIDs []int             `json:"agentTerminalIds"`
		Text             *string           `json:"text"`
		AgentText        string            `json:"agentText"`
		ShellTexts       map[string]string `json:"shellTexts"`
		ShellErrors      map[string]string `json:"shellErrors"`
		Submit           bool              `json:"submit"`
		Focus            bool              `json:"focus"`
		BracketedPaste   *bool             `json:"bracketedPaste"`
		ChooseTarget     bool              `json:"chooseTarget"`
		StartIfNeeded    bool              `json:"startIfNeeded"`
		TargetMode       string            `json:"targetMode"`
	}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	if fields.Text == nil {
		return errors.New("terminal action requires text")
	}
	t.TerminalID = fields.TerminalID
	t.AgentTerminalIDs = fields.AgentTerminalIDs
	t.Text = *fields.Text
	t.AgentText = fields.AgentText
	t.ShellTexts = fields.ShellTexts
	t.ShellErrors = fields.ShellErrors
	t.Submit = fields.Submit
	t.Focus = fields.Focus
	t.BracketedPaste = fields.BracketedPaste
	t.ChooseTarget = fields.ChooseTarget
	t.StartIfNeeded = fields.StartIfNeeded
	t.TargetMode = fields.TargetMode
	return nil
}

type StatusBarResult struct {
	Text            string `json:"text"`
	ShortText       string `json:"shortText,omitempty"`
	Tooltip         string `json:"tooltip,omitempty"`
	Tone            string `json:"tone,omitempty"`
	IntervalSeconds int    `json:"intervalSeconds,omitempty"`
}

func (s *StatusBarResult) UnmarshalJSON(raw []byte) error {
	var fields struct {
		Text            *string `json:"text"`
		ShortText       string  `json:"shortText"`
		Tooltip         string  `json:"tooltip"`
		Tone            string  `json:"tone"`
		IntervalSeconds int     `json:"intervalSeconds"`
	}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	if fields.Text == nil {
		return errors.New("statusBar result requires text")
	}
	s.Text = *fields.Text
	s.ShortText = fields.ShortText
	s.Tooltip = fields.Tooltip
	s.Tone = fields.Tone
	s.IntervalSeconds = fields.IntervalSeconds
	return nil
}

type InlineCompletionItem struct {
	Text string `json:"text"`
}

func (i *InlineCompletionItem) UnmarshalJSON(raw []byte) error {
	var fields struct {
		Text *string `json:"text"`
	}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	if fields.Text == nil {
		return errors.New("inlineCompletion item requires text")
	}
	i.Text = *fields.Text
	return nil
}

type InlineCompletionResult struct {
	Items []InlineCompletionItem `json:"items"`
}

func (r *InlineCompletionResult) UnmarshalJSON(raw []byte) error {
	var fields struct {
		Items *[]InlineCompletionItem `json:"items"`
	}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	if fields.Items == nil {
		return errors.New("inlineCompletion result requires items")
	}
	r.Items = *fields.Items
	return nil
}

type PopoverTab struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Kind  string `json:"kind,omitempty"`
	Text  string `json:"text"`
}

func (t *PopoverTab) UnmarshalJSON(raw []byte) error {
	var fields struct {
		ID    *string `json:"id"`
		Title *string `json:"title"`
		Kind  string  `json:"kind"`
		Text  *string `json:"text"`
	}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	if fields.ID == nil || fields.Title == nil || fields.Text == nil {
		return errors.New("popover tab requires id, title, and text")
	}
	t.ID, t.Title, t.Kind, t.Text = *fields.ID, *fields.Title, fields.Kind, *fields.Text
	return nil
}

type Popover struct {
	Anchor         string       `json:"anchor,omitempty"`
	Title          string       `json:"title,omitempty"`
	Subtitle       string       `json:"subtitle,omitempty"`
	Footer         string       `json:"footer,omitempty"`
	Kind           string       `json:"kind,omitempty"`
	Text           string       `json:"text,omitempty"`
	Tabs           []PopoverTab `json:"tabs,omitempty"`
	ActiveTab      string       `json:"activeTab,omitempty"`
	Width          int          `json:"width,omitempty"`
	MaxHeight      int          `json:"maxHeight,omitempty"`
	RefreshSeconds int          `json:"refreshSeconds,omitempty"`
}

type Result struct {
	Pending          bool                    `json:"pending,omitempty"`
	Title            string                  `json:"title,omitempty"`
	Message          string                  `json:"message,omitempty"`
	Body             string                  `json:"body,omitempty"`
	Edits            []Edit                  `json:"edits,omitempty"`
	Preview          *Preview                `json:"preview,omitempty"`
	Popover          *Popover                `json:"popover,omitempty"`
	Terminal         *TerminalAction         `json:"terminal,omitempty"`
	StatusBar        *StatusBarResult        `json:"statusBar,omitempty"`
	InlineCompletion *InlineCompletionResult `json:"inlineCompletion,omitempty"`
}
type Preview struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
	Mode string `json:"mode,omitempty"`
}

func (p *Preview) UnmarshalJSON(raw []byte) error {
	var fields struct {
		Kind *string `json:"kind"`
		Text *string `json:"text"`
		Mode string  `json:"mode"`
	}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	if fields.Kind == nil || fields.Text == nil {
		return errors.New("preview requires kind and text")
	}
	p.Kind, p.Text, p.Mode = *fields.Kind, *fields.Text, fields.Mode
	return nil
}

type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *RPCError) Error() string { return e.Message }

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      uint64          `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *RPCError       `json:"error"`
}
type boundedLog struct {
	sync.Mutex
	data     []byte
	window   time.Time
	bytes    int
	overflow func(error)
}

func (l *boundedLog) Write(p []byte) (int, error) {
	l.Lock()
	n := len(p)
	now := time.Now()
	if now.Sub(l.window) >= time.Second {
		l.window = now
		l.bytes = 0
	}
	l.bytes += n
	over := l.bytes > 1024*1024
	if len(p) > 16384 {
		p = p[len(p)-16384:]
	}
	l.data = append(l.data, p...)
	if len(l.data) > 16384 {
		l.data = append([]byte(nil), l.data[len(l.data)-16384:]...)
	}
	callback := l.overflow
	l.Unlock()
	if over {
		err := errors.New("plugin stderr exceeds 1 MiB per second")
		if callback != nil {
			callback(err)
		}
		return n, err
	}
	return n, nil
}
func (l *boundedLog) String() string { l.Lock(); defer l.Unlock(); return string(l.data) }

type pluginWorker interface {
	call(ctx context.Context, method string, params, out any) error
	ping(ctx context.Context) error
	stop()
	doneChan() <-chan struct{}
	faultChan() <-chan error
	logString() string
}

func startWorker(entry Entry) (pluginWorker, error) {
	return startProcess(entry)
}

func startWorkerWithContext(ctx context.Context, entry Entry) (pluginWorker, error) {
	return startProcessWithContext(ctx, entry)
}

type process struct {
	cmd        *exec.Cmd
	procHandle *pluginProcHandle
	in         io.WriteCloser
	out        io.ReadCloser
	responses  chan response
	readErr    chan error
	done       chan struct{}
	log        boundedLog
	seq        uint64
	once       sync.Once
	scratch    string
}

func (p *process) doneChan() <-chan struct{} { return p.done }
func (p *process) faultChan() <-chan error   { return p.readErr }
func (p *process) logString() string         { return p.log.String() }

func startProcess(entry Entry) (*process, error) {
	return startProcessWithContext(context.Background(), entry)
}

func startProcessWithContext(ctx context.Context, entry Entry) (*process, error) {
	current, err := ReadManifest(entry.Directory)
	if err != nil {
		return nil, fmt.Errorf("plugin package verification failed: %w", err)
	}
	if current.Fingerprint != entry.Fingerprint {
		return nil, errors.New("plugin package changed; refresh and review it before running")
	}
	argv := entry.Manifest.Command
	executable := argv[0]
	args := append([]string(nil), argv[1:]...)
	if filepath.IsAbs(executable) || strings.ContainsAny(executable, `/\`) {
		if !filepath.IsAbs(executable) {
			executable = filepath.Join(entry.Directory, filepath.FromSlash(executable))
		}
		executable = resolveRelativeExecutableForOS(goruntime.GOOS, executable, os.Stat)
	} else if goruntime.GOOS == "windows" && strings.EqualFold(executable, "python3") {
		pyExe, prefixArgs, ok := resolveWindowsPython3(ctx)
		if !ok {
			return nil, errors.New("python3 runtime not found on Windows; install Python 3 (python3, python, or py -3) or install the native Go plugin from Store")
		}
		executable = pyExe
		if len(prefixArgs) > 0 {
			args = append(prefixArgs, args...)
		}
	} else {
		var err error
		if res, rErr := toolpath.FromContext(ctx).Resolve(toolpath.ResolveRequest{
			ToolID:            executable,
			Primary:           toolpath.Candidate{Command: executable},
			AllowProjectLocal: false,
			DisallowBatch:     true,
		}); rErr == nil {
			executable = res.Path
		} else {
			executable, err = exec.LookPath(executable)
			if err != nil {
				return nil, err
			}
		}
	}
	// Keep the logical executable path: CPython uses it to detect a virtualenv.
	// The sandbox separately allows the resolved binary and runtime libraries.
	executable, err = filepath.Abs(executable)
	if err != nil {
		return nil, err
	}
	if err := validatePluginExecutableForOS(goruntime.GOOS, executable); err != nil {
		return nil, err
	}
	scratch, err := os.MkdirTemp("", "sunbook-plugin-"+entry.Manifest.ID+"-*")
	if err != nil {
		return nil, err
	}
	canonicalScratch, err := filepath.EvalSymlinks(scratch)
	if err != nil {
		os.RemoveAll(scratch)
		return nil, err
	}
	scratch = canonicalScratch
	started := false
	defer func() {
		if !started {
			os.RemoveAll(scratch)
		}
	}()
	cmd, err := isolatedCommand(entry, executable, args, scratch)
	if err != nil {
		return nil, err
	}
	cmd.Dir = entry.Directory
	cmd.Env = pluginEnvironment(scratch, executable)
	configurePluginCmd(cmd)
	cmd.WaitDelay = 500 * time.Millisecond
	p := &process{cmd: cmd, scratch: scratch, responses: make(chan response, 1), readErr: make(chan error, 1), done: make(chan struct{})}
	p.in, err = cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	p.out, err = cmd.StdoutPipe()
	if err != nil {
		p.in.Close()
		return nil, err
	}
	p.log.overflow = func(err error) {
		select {
		case p.readErr <- err:
		default:
		}
	}
	cmd.Stderr = &p.log
	if err = cmd.Start(); err != nil {
		p.in.Close()
		p.out.Close()
		return nil, err
	}
	p.procHandle = attachPluginProcess(cmd)
	started = true
	go func() {
		defer func() {
			if r := recover(); r != nil {
				select {
				case p.readErr <- fmt.Errorf("plugin response panic: %v", r):
				default:
				}
			}
		}()
		scanner := bufio.NewScanner(p.out)
		scanner.Buffer(make([]byte, 4096), MaxMessage)
		for scanner.Scan() {
			var r response
			if !utf8.Valid(scanner.Bytes()) {
				select {
				case p.readErr <- errors.New("plugin output is not UTF-8"):
				default:
				}
				return
			}
			if err := json.Unmarshal(scanner.Bytes(), &r); err != nil {
				select {
				case p.readErr <- fmt.Errorf("invalid plugin JSON: %w", err):
				default:
				}
				return
			}
			select {
			case p.responses <- r:
			case <-p.done:
				return
			}
		}
		err := scanner.Err()
		if err == nil {
			err = io.EOF
		}
		select {
		case p.readErr <- err:
		default:
		}
	}()
	go func() { _ = cmd.Wait(); closePluginProcHandle(p.procHandle); close(p.done) }()
	return p, nil
}
func (p *process) stop() {
	p.once.Do(func() {
		killPluginProcess(p.cmd, p.procHandle)
		p.in.Close()
		p.out.Close()
		if goruntime.GOOS == "windows" {
			select {
			case <-p.done:
			case <-time.After(500 * time.Millisecond):
			}
		}
		os.RemoveAll(p.scratch)
	})
}
func (p *process) call(ctx context.Context, method string, params any, result any) error {
	p.seq++
	raw, err := json.Marshal(struct {
		JSONRPC string `json:"jsonrpc"`
		ID      uint64 `json:"id"`
		Method  string `json:"method"`
		Params  any    `json:"params"`
	}{"2.0", p.seq, method, params})
	if err != nil {
		return err
	}
	if len(raw)+1 > MaxMessage {
		return &RPCError{Code: -32602, Message: "plugin request exceeds 4 MiB; use a smaller document"}
	}
	written := make(chan error, 1)
	go func() { _, err := io.Copy(p.in, bytes.NewReader(append(raw, '\n'))); written <- err }()
	select {
	case err = <-written:
		if err != nil {
			return err
		}
	case <-ctx.Done():
		p.stop()
		return ctx.Err()
	case <-p.done:
		return errors.New("plugin process exited")
	}
	select {
	case r := <-p.responses:
		select {
		case err := <-p.readErr:
			return err
		default:
		}
		if r.JSONRPC != "2.0" || r.ID != p.seq || (r.Error == nil) == (len(r.Result) == 0) {
			return errors.New("plugin response has an invalid envelope or request id")
		}
		if r.Error != nil {
			if len(r.Error.Message) == 0 || len(r.Error.Message) > 4096 {
				return errors.New("plugin returned an invalid error message")
			}
			return r.Error
		}
		if result != nil {
			if err := json.Unmarshal(r.Result, result); err != nil {
				return fmt.Errorf("invalid plugin result: %w", err)
			}
		}
		return nil
	case err := <-p.readErr:
		return err
	case <-p.done:
		select {
		case r := <-p.responses:
			if r.ID == p.seq && r.Error != nil {
				return r.Error
			}
		default:
		}
		return errors.New("plugin process exited")
	case <-ctx.Done():
		p.stop()
		return ctx.Err()
	}
}

func (p *process) ping(ctx context.Context) error {
	var pong map[string]json.RawMessage
	if err := p.call(ctx, "ping", struct{}{}, &pong); err != nil {
		return err
	}
	if pong == nil {
		return errors.New("plugin health result must be an object")
	}
	return nil
}
func (r *Result) UnmarshalJSON(raw []byte) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("plugin command result must be an object")
	}
	type alias Result
	return json.Unmarshal(raw, (*alias)(r))
}
