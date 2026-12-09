package plugin

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

type State string

const (
	Disabled    State = "disabled"
	Review      State = "review required"
	Starting    State = "starting"
	Ready       State = "ready"
	Busy        State = "running"
	Restarting  State = "restarting"
	Quarantined State = "quarantined"
	Invalid     State = "invalid"
)

type Status struct {
	Entry      Entry
	State      State
	Error, Log string
	Failures   int
	RetryAt    time.Time
}
type callResult struct {
	result Result
	err    error
}
type callJob struct {
	ctx        context.Context
	invocation Invocation
	result     chan callResult
}
type runtime struct {
	entry    Entry
	ctx      context.Context
	cancel   context.CancelFunc
	jobs     chan callJob
	done     chan struct{}
	mu       sync.Mutex
	status   Status
	inFlight int
	changed  func()
	failures []time.Time
}

var ErrPluginBusy = errors.New("plugin is busy")

var retryDelays = []time.Duration{500 * time.Millisecond, 2 * time.Second, 5 * time.Second}

func newRuntime(parent context.Context, entry Entry, changed func()) *runtime {
	return newRuntimeWithHealth(parent, entry, changed, 30*time.Second)
}
func newRuntimeWithHealth(parent context.Context, entry Entry, changed func(), healthEvery time.Duration) *runtime {
	ctx, cancel := context.WithCancel(parent)
	r := &runtime{entry: entry, ctx: ctx, cancel: cancel, jobs: make(chan callJob, 16), done: make(chan struct{}), changed: changed, status: Status{Entry: entry, State: Starting}}
	go r.loop(healthEvery)
	return r
}
func (r *runtime) snapshot() Status { r.mu.Lock(); defer r.mu.Unlock(); return r.status }
func (r *runtime) set(state State, err error, p pluginWorker, retry time.Time) {
	r.mu.Lock()
	r.status.State = state
	r.status.RetryAt = retry
	r.status.Error = ""
	if err != nil {
		r.status.Error = err.Error()
	}
	if p != nil {
		r.status.Log = p.logString()
	}
	r.status.Failures = len(r.failures)
	r.mu.Unlock()
	r.changed()
}
func (r *runtime) invoke(ctx context.Context, inv Invocation) (Result, error) {
	job := callJob{ctx: ctx, invocation: inv, result: make(chan callResult, 1)}
	r.mu.Lock()
	state := r.status.State
	if state != Ready && state != Busy {
		r.mu.Unlock()
		return Result{}, fmt.Errorf("plugin is %s", state)
	}
	select {
	case <-r.ctx.Done():
		r.mu.Unlock()
		return Result{}, errors.New("plugin stopped")
	default:
	}
	select {
	case r.jobs <- job:
		r.inFlight++
	default:
		r.mu.Unlock()
		return Result{}, errors.New("plugin command queue is full")
	}
	r.mu.Unlock()
	select {
	case got := <-job.result:
		return got.result, got.err
	case <-ctx.Done():
		return Result{}, ctx.Err()
	case <-r.ctx.Done():
		return Result{}, errors.New("plugin stopped")
	}
}
func (r *runtime) invokeStatusBar(ctx context.Context, inv Invocation) (Result, error) {
	inv.statusBarPoll = true
	return r.invokeNonBlocking(ctx, inv)
}

func (r *runtime) invokeInlineCompletion(ctx context.Context, inv Invocation) (Result, error) {
	inv.inlineCompletionPoll = true
	return r.invokeNonBlocking(ctx, inv)
}

func (r *runtime) invokePopoverRefresh(ctx context.Context, inv Invocation) (Result, error) {
	inv.popoverRefresh = true
	return r.invokeNonBlocking(ctx, inv)
}

func (r *runtime) invokeNonBlocking(ctx context.Context, inv Invocation) (Result, error) {
	job := callJob{ctx: ctx, invocation: inv, result: make(chan callResult, 1)}
	r.mu.Lock()
	state := r.status.State
	if state == Busy || (state == Ready && r.inFlight > 0) {
		r.mu.Unlock()
		return Result{}, ErrPluginBusy
	}
	if state != Ready {
		r.mu.Unlock()
		return Result{}, fmt.Errorf("plugin is %s", state)
	}
	select {
	case <-r.ctx.Done():
		r.mu.Unlock()
		return Result{}, errors.New("plugin stopped")
	default:
	}
	select {
	case r.jobs <- job:
		r.inFlight++
	default:
		r.mu.Unlock()
		return Result{}, ErrPluginBusy
	}
	r.mu.Unlock()
	select {
	case got := <-job.result:
		return got.result, got.err
	case <-ctx.Done():
		return Result{}, ctx.Err()
	case <-r.ctx.Done():
		return Result{}, errors.New("plugin stopped")
	}
}
func (r *runtime) fault(err error, p pluginWorker) (time.Duration, bool) {
	now := time.Now()
	valid := r.failures[:0]
	for _, t := range r.failures {
		if now.Sub(t) < time.Minute {
			valid = append(valid, t)
		}
	}
	r.failures = append(valid, now)
	if p != nil {
		p.stop()
	}
	if len(r.failures) > len(retryDelays) {
		r.set(Quarantined, err, p, time.Time{})
		return 0, false
	}
	delay := retryDelays[len(r.failures)-1]
	r.set(Restarting, err, p, now.Add(delay))
	return delay, true
}
func (r *runtime) loop(healthEvery time.Duration) {
	defer close(r.done)
	var p pluginWorker
	defer func() {
		if p != nil {
			p.stop()
		}
	}()
	retry := time.NewTimer(0)
	defer retry.Stop()
	health := time.NewTicker(healthEvery)
	defer health.Stop()
	scheduleFault := func(err error) {
		delay, again := r.fault(err, p)
		p = nil
		if again {
			retry.Reset(delay)
		}
	}
	for {
		var exited <-chan struct{}
		var faults <-chan error
		if p != nil {
			exited = p.doneChan()
			faults = p.faultChan()
		}
		select {
		case <-r.ctx.Done():
			return
		case <-retry.C:
			r.set(Starting, nil, nil, time.Time{})
			var err error
			p, err = startWorkerWithContext(r.ctx, r.entry)
			if err == nil {
				ctx, cancel := context.WithTimeout(r.ctx, 3*time.Second)
				var hello struct {
					ProtocolVersion int `json:"protocolVersion"`
				}
				err = p.call(ctx, "initialize", map[string]any{"protocolVersion": ProtocolVersion, "host": "SunBook", "capabilities": []string{"commands", "document.read", "document.edit", "preview.markdown", "preview.markdown.static", "preview.markdown.poll", "popover.v1", "settings.v1", "settings.test.v1", "terminal.write.v1", "toolbar.editor.v1", "statusbar.v1", "completion.inline.v1", "host.metrics.v1", "workspace.context.v1", "network.proxy.v1"}}, &hello)
				cancel()
				if err == nil && hello.ProtocolVersion != ProtocolVersion {
					err = errors.New("plugin selected an incompatible protocol")
				}
			}
			if err != nil {
				scheduleFault(err)
				continue
			}
			r.set(Ready, nil, p, time.Time{})
		case err := <-faults:
			scheduleFault(err)
		case <-exited:
			scheduleFault(errors.New("plugin process exited"))
		case job := <-r.jobs:
			finished := false
			finish := func() {
				if finished {
					return
				}
				finished = true
				r.mu.Lock()
				if r.inFlight > 0 {
					r.inFlight--
				}
				r.mu.Unlock()
			}
			func() {
				defer finish()
				if job.ctx.Err() != nil {
					finish()
					job.result <- callResult{err: job.ctx.Err()}
					return
				}
				if p == nil {
					finish()
					job.result <- callResult{err: fmt.Errorf("plugin is %s", r.snapshot().State)}
					return
				}
				quietPoll := job.invocation.statusBarPoll || job.invocation.inlineCompletionPoll || job.invocation.popoverRefresh
				timeout := 5 * time.Second
				if quietPoll {
					timeout = 2 * time.Second
				} else {
					r.set(Busy, nil, p, time.Time{})
				}
				ctx, cancel := context.WithTimeout(job.ctx, timeout)
				stop := context.AfterFunc(r.ctx, cancel)
				var result Result
				err := p.call(ctx, "execute", job.invocation, &result)
				stop()
				cancel()
				if err == nil && (len(result.Body) > 256*1024 || len(result.Message) > 4096 || len(result.Title) > 200 || len(result.Edits) > 10000) {
					err = errors.New("plugin result exceeds display or edit limits")
				}
				if err == nil && !r.entry.Manifest.Allows(EditDocument) && len(result.Edits) > 0 {
					err = &RPCError{Code: -32602, Message: "plugin lacks document.edit permission"}
				}
				if err == nil && result.Preview != nil {
					preview := result.Preview
					if (preview.Mode != "" && preview.Mode != "static") || preview.Kind != "markdown" || len(preview.Text) > 1024*1024 || !utf8.ValidString(preview.Text) || strings.ContainsRune(preview.Text, 0) {
						err = errors.New("invalid Markdown preview; expected UTF-8 text up to 1 MiB without NUL")
					}
				}
				if err == nil && result.Preview != nil && result.Preview.Mode == "static" && len(result.Edits) > 0 {
					err = &RPCError{Code: -32602, Message: "static previews cannot propose document edits"}
				}
				if err == nil && r.entry.Manifest.IsSettingsTest(job.invocation.Command) && (len(result.Edits) > 0 || result.Preview != nil || result.Popover != nil || result.Terminal != nil || result.StatusBar != nil || result.InlineCompletion != nil) {
					err = &RPCError{Code: -32602, Message: "configuration tests must return text without document edits, previews, popovers, terminal, status bar or inline completion actions"}
				}
				if err == nil && job.invocation.statusBarPoll && (len(result.Edits) > 0 || result.Preview != nil || result.Popover != nil || result.Terminal != nil || result.InlineCompletion != nil) {
					err = &RPCError{Code: -32602, Message: "status bar polls cannot return document edits, previews, popovers, terminal or inline completion actions"}
				}
				if err == nil && job.invocation.inlineCompletionPoll && (len(result.Edits) > 0 || result.Preview != nil || result.Popover != nil || result.Terminal != nil || result.StatusBar != nil) {
					err = &RPCError{Code: -32602, Message: "inline completion calls cannot return document edits, previews, popovers, terminal or status bar actions"}
				}
				if err == nil && job.invocation.popoverRefresh && (len(result.Edits) > 0 || result.Preview != nil || result.Terminal != nil || result.InlineCompletion != nil) {
					err = &RPCError{Code: -32602, Message: "popover refreshes cannot return document edits, previews, terminal or inline completion actions"}
				}
				if err == nil && !job.invocation.inlineCompletionPoll && result.InlineCompletion != nil {
					err = &RPCError{Code: -32602, Message: "inlineCompletion results are only valid for inline completion invocations"}
				}
				if err == nil && result.Popover != nil {
					if len(result.Edits) > 0 || result.Preview != nil || result.Terminal != nil || result.InlineCompletion != nil {
						err = &RPCError{Code: -32602, Message: "popover cannot be combined with document edits, previews, terminal or inline completion actions"}
					} else if popErr := validatePopoverResult(result.Popover); popErr != nil {
						err = popErr
					}
				}
				if err == nil && result.InlineCompletion != nil {
					if icErr := validateInlineCompletionResult(result.InlineCompletion); icErr != nil {
						err = icErr
					}
				}
				if err == nil && result.StatusBar != nil {
					if sbErr := validateStatusBarResult(result.StatusBar); sbErr != nil {
						err = sbErr
					}
				}
				if err == nil && result.Terminal != nil {
					act := result.Terminal
					if !r.entry.Manifest.Allows(WriteTerminal) {
						err = &RPCError{Code: -32602, Message: "plugin lacks terminal.write permission"}
					} else if len(result.Edits) > 0 || result.Preview != nil {
						err = &RPCError{Code: -32602, Message: "terminal actions cannot be combined with document edits or previews"}
					} else if act.TerminalID < 0 || !validAgentTerminalIDs(act.AgentTerminalIDs) || !validShellTexts(act.ShellTexts) || !validShellErrors(act.ShellErrors) || act.Text == "" || len(act.Text) > MaxTerminalText || !utf8.ValidString(act.Text) || strings.ContainsRune(act.Text, 0) ||
						(act.AgentText != "" && (len(act.AgentText) > MaxTerminalText || !utf8.ValidString(act.AgentText) || strings.ContainsRune(act.AgentText, 0))) ||
						(act.TargetMode != "" && act.TargetMode != "auto" && act.TargetMode != "agent" && act.TargetMode != "shell") {
						err = errors.New("invalid terminal action; expected non-empty UTF-8 text up to 256 KiB without NUL")
					}
				}
				var applicationError *RPCError
				if err != nil && !errors.As(err, &applicationError) {
					finish()
					scheduleFault(err)
				} else {
					finish()
					if !quietPoll {
						r.set(Ready, nil, p, time.Time{})
					}
				}
				job.result <- callResult{result: result, err: err}
			}()
		case <-health.C:
			if p == nil {
				continue
			}
			ctx, cancel := context.WithTimeout(r.ctx, 2*time.Second)
			err := p.ping(ctx)
			cancel()
			if err != nil {
				scheduleFault(err)
			}
		}
	}
}

func validAgentTerminalIDs(ids []int) bool {
	if len(ids) > 64 {
		return false
	}
	for _, id := range ids {
		if id <= 0 {
			return false
		}
	}
	return true
}

func validShellFamilyKey(k string) bool {
	switch k {
	case "posix", "powershell", "cmd":
		return true
	}
	return false
}

func validShellTexts(texts map[string]string) bool {
	if len(texts) > 3 {
		return false
	}
	total := 0
	for k, txt := range texts {
		if !validShellFamilyKey(k) || txt == "" || len(txt) > MaxTerminalText || !utf8.ValidString(txt) || strings.ContainsRune(txt, 0) {
			return false
		}
		total += len(txt)
		if total > 3*MaxTerminalText {
			return false
		}
	}
	return true
}

func validShellErrors(errs map[string]string) bool {
	if len(errs) > 3 {
		return false
	}
	for k, msg := range errs {
		if !validShellFamilyKey(k) || msg == "" || len(msg) > MaxShellErrorBytes || !utf8.ValidString(msg) || strings.IndexFunc(msg, unicode.IsControl) >= 0 {
			return false
		}
	}
	return true
}

func validateStatusBarResult(sb *StatusBarResult) error {
	if sb == nil {
		return nil
	}
	if !validStatusBarText(sb.Text, 160, 64) {
		return errors.New("invalid statusBar text; expected single-line UTF-8 up to 64 columns without control characters")
	}
	if sb.ShortText != "" && !validStatusBarText(sb.ShortText, 80, 32) {
		return errors.New("invalid statusBar shortText; expected single-line UTF-8 up to 32 columns without control characters")
	}
	if sb.Tooltip != "" && !validStatusBarText(sb.Tooltip, 200, 200) {
		return errors.New("invalid statusBar tooltip; expected single-line UTF-8 up to 200 bytes without control characters")
	}
	switch sb.Tone {
	case "", "normal", "muted", "accent", "success", "warning", "danger":
	default:
		return errors.New("invalid statusBar tone")
	}
	if sb.IntervalSeconds < 0 || sb.IntervalSeconds > 300 {
		return errors.New("invalid statusBar intervalSeconds; expected 1–300")
	}
	return nil
}

func validateInlineCompletionResult(ic *InlineCompletionResult) error {
	if ic == nil {
		return nil
	}
	if len(ic.Items) > MaxInlineCompletionItems {
		return fmt.Errorf("inlineCompletion returned more than %d items", MaxInlineCompletionItems)
	}
	for i := range ic.Items {
		txt := ic.Items[i].Text
		if !utf8.ValidString(txt) || strings.ContainsRune(txt, 0) {
			return errors.New("invalid inlineCompletion text; expected UTF-8 without NUL")
		}
		txt = strings.ReplaceAll(txt, "\r\n", "\n")
		txt = strings.ReplaceAll(txt, "\r", "\n")
		if len(txt) > MaxInlineCompletionText {
			return fmt.Errorf("inlineCompletion item exceeds %d bytes", MaxInlineCompletionText)
		}
		if strings.Count(txt, "\n")+1 > MaxInlineCompletionLines {
			return fmt.Errorf("inlineCompletion item exceeds %d lines", MaxInlineCompletionLines)
		}
		for _, r := range txt {
			if unicode.IsControl(r) && r != '\n' && r != '\t' {
				return errors.New("invalid inlineCompletion text; disallowed control characters")
			}
			if unicode.Is(unicode.Cf, r) {
				return errors.New("invalid inlineCompletion text; disallowed format characters")
			}
		}
		ic.Items[i].Text = txt
	}
	return nil
}

func popoverValidationError(msg string) error {
	return &RPCError{Code: -32602, Message: msg}
}

func validatePopoverResult(pop *Popover) error {
	if pop == nil {
		return nil
	}
	switch pop.Anchor {
	case "", "statusBar":
	default:
		return popoverValidationError("invalid popover anchor; expected statusBar")
	}
	if pop.Title != "" && !validStatusBarText(pop.Title, MaxPopoverTitleBytes, MaxPopoverTitleCols) {
		return popoverValidationError("invalid popover title; expected single-line UTF-8 up to 120 bytes and 80 columns without control characters")
	}
	if pop.Subtitle != "" && !validStatusBarText(pop.Subtitle, MaxPopoverSubtitleBytes, MaxPopoverSubtitleCols) {
		return popoverValidationError("invalid popover subtitle; expected single-line UTF-8 up to 160 bytes and 120 columns without control characters")
	}
	if pop.Footer != "" && !validStatusBarText(pop.Footer, MaxPopoverFooterBytes, MaxPopoverFooterCols) {
		return popoverValidationError("invalid popover footer; expected single-line UTF-8 up to 160 bytes and 120 columns without control characters")
	}
	if pop.Width < 0 || pop.Width > 120 {
		return popoverValidationError("invalid popover width; expected 0..120")
	}
	if pop.MaxHeight < 0 || pop.MaxHeight > 60 {
		return popoverValidationError("invalid popover maxHeight; expected 0..60")
	}
	if pop.RefreshSeconds < 0 || pop.RefreshSeconds > 300 {
		return popoverValidationError("invalid popover refreshSeconds; expected 0..300")
	}
	if len(pop.Tabs) > 0 {
		if len(pop.Tabs) > MaxPopoverTabs {
			return popoverValidationError(fmt.Sprintf("popover supports at most %d tabs", MaxPopoverTabs))
		}
		seenIDs := make(map[string]bool, len(pop.Tabs))
		totalBytes := 0
		for _, tab := range pop.Tabs {
			if strings.TrimSpace(tab.ID) == "" || !validStatusBarText(tab.ID, MaxPopoverTabIDBytes, MaxPopoverTabIDCols) || seenIDs[tab.ID] {
				return popoverValidationError("invalid or duplicate popover tab id")
			}
			seenIDs[tab.ID] = true
			if strings.TrimSpace(tab.Title) == "" || !validStatusBarText(tab.Title, MaxPopoverTabTitleBytes, MaxPopoverTabTitleCols) {
				return popoverValidationError("invalid popover tab title; expected non-empty single-line UTF-8 up to 96 bytes and 24 columns")
			}
			if tab.Kind != "" && tab.Kind != "markdown" {
				return popoverValidationError("invalid popover tab kind; expected markdown")
			}
			if len(tab.Text) > MaxPopoverTextBytes || !utf8.ValidString(tab.Text) || strings.ContainsRune(tab.Text, 0) {
				return popoverValidationError("invalid popover tab text; expected UTF-8 up to 256 KiB without NUL")
			}
			totalBytes += len(tab.Text)
			if totalBytes > MaxPopoverTotalTextBytes {
				return popoverValidationError("popover tab text exceeds 512 KiB total limit")
			}
		}
		if pop.ActiveTab != "" && !seenIDs[pop.ActiveTab] {
			return popoverValidationError("popover activeTab does not match any declared tab id")
		}
		return nil
	}
	if pop.Kind != "" && pop.Kind != "markdown" {
		return popoverValidationError("invalid popover kind; expected markdown")
	}
	if len(pop.Text) > MaxPopoverTextBytes || !utf8.ValidString(pop.Text) || strings.ContainsRune(pop.Text, 0) {
		return popoverValidationError("invalid popover text; expected UTF-8 up to 256 KiB without NUL")
	}
	if pop.ActiveTab != "" {
		return popoverValidationError("popover activeTab requires tabs")
	}
	return nil
}
