// Package sunbookplugin implements the SunBook Plugin API v1 using only the Go
// standard library.
//
// stdout is reserved for newline-delimited JSON-RPC 2.0 responses. Use stderr
// for diagnostic logging. All document selection and edit offsets are UTF-8
// byte offsets in the immutable document snapshot supplied by the host.
package sunbookplugin

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
)

const (
	APIVersion = 1

	MaxMessage               = 4 * 1024 * 1024
	MaxTitleBytes            = 200
	MaxMessageBytes          = 4096
	MaxBodyBytes             = 256 * 1024
	MaxEdits                 = 10000
	MaxPreviewBytes          = 1024 * 1024
	MaxTerminalText          = 256 * 1024
	MaxShellErrorBytes       = 1024
	MaxAgentTerminalIDs      = 64
	MaxStatusBarTextBytes    = 160
	MaxStatusBarShortBytes   = 80
	MaxStatusBarTooltipBytes = 200
	MaxInlineCompletionText  = 8 * 1024
	MaxInlineCompletionLines = 32
	MaxInlineCompletionItems = 3
	MaxPopoverTabs           = 8
	MaxPopoverTitleBytes     = 120
	MaxPopoverTitleCols      = 80
	MaxPopoverSubtitleBytes  = 160
	MaxPopoverSubtitleCols   = 120
	MaxPopoverFooterBytes    = 160
	MaxPopoverFooterCols     = 120
	MaxPopoverTabIDBytes     = 64
	MaxPopoverTabIDCols      = 64
	MaxPopoverTabTitleBytes  = 96
	MaxPopoverTabTitleCols   = 24
	MaxPopoverTextBytes      = 256 * 1024
	MaxPopoverTotalTextBytes = 512 * 1024
)

// Error represents a JSON-RPC 2.0 application or protocol error returned to
// SunBook without terminating the plugin process.
type Error struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

// NewError constructs an application-level plugin error (JSON-RPC code -32000).
func NewError(message string) *Error {
	return &Error{Code: -32000, Message: message}
}

// NewErrorWithCode constructs a plugin error with an explicit JSON-RPC code.
func NewErrorWithCode(code int, message string) *Error {
	return &Error{Code: code, Message: message}
}

// Errorf formats an application-level plugin error (JSON-RPC code -32000).
func Errorf(format string, args ...any) *Error {
	return NewError(fmt.Sprintf(format, args...))
}

// Position identifies a UTF-8 byte selection range in a Document snapshot.
// Anchor may be greater than Head for reversed selections.
type Position struct {
	Anchor int `json:"anchor"`
	Head   int `json:"head"`
}

// Document is the immutable text snapshot provided by SunBook when the plugin
// holds document.read permission.
type Document struct {
	Path       string     `json:"path"`
	Version    int        `json:"version"`
	Text       string     `json:"text"`
	Selections []Position `json:"selections"`
}

// TerminalInfo describes metadata for a SunBook built-in terminal session
// (never terminal output or scrollback) when terminal.write is granted.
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

// InlineCompletionContext provides bounded cursor context windows for
// completion.inline.v1 providers.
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

// Edit replaces UTF-8 byte range [Start, End) in the supplied document snapshot.
type Edit struct {
	Start int    `json:"start"`
	End   int    `json:"end"`
	Text  string `json:"text"`
}

// Preview displays a split Markdown pane beside the source document.
// Mode "" renders live edits; Mode "static" renders read-only independent Markdown.
type Preview struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
	Mode string `json:"mode,omitempty"`
}

// TerminalAction sends sanitized text to a SunBook built-in terminal or agent.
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

// StatusBarResult updates a persistent bottom status bar widget (statusbar.v1).
type StatusBarResult struct {
	Text            string `json:"text"`
	ShortText       string `json:"shortText,omitempty"`
	Tooltip         string `json:"tooltip,omitempty"`
	Tone            string `json:"tone,omitempty"`
	IntervalSeconds int    `json:"intervalSeconds,omitempty"`
}

// InlineCompletionItem represents a single ghost-text completion suggestion.
type InlineCompletionItem struct {
	Text string `json:"text"`
}

// InlineCompletionResult returns 0..3 ghost-text completion candidates.
type InlineCompletionResult struct {
	Items []InlineCompletionItem `json:"items"`
}

// PopoverTab defines one switchable tab inside a floating plugin Popover.
type PopoverTab struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Kind  string `json:"kind,omitempty"`
	Text  string `json:"text"`
}

// Popover displays a transient floating overlay card (popover.v1) anchored
// above the bottom-right status bar without opening a separate split or tab.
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

// Result is returned from an execute command handler.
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

// WorkspaceContext describes the active workspace (local or Remote-SSH)
// supplied when the host advertises workspace.context.v1.
type WorkspaceContext struct {
	IsRemote   bool   `json:"isRemote"`
	Host       string `json:"host,omitempty"`
	OS         string `json:"os,omitempty"`
	Arch       string `json:"arch,omitempty"`
	Root       string `json:"root,omitempty"`
	Generation uint64 `json:"generation,omitempty"`
}

// HostCoreUsage holds per-core CPU percentages in a HostMetrics snapshot.
type HostCoreUsage struct {
	Core          int     `json:"core"`
	Percent       float64 `json:"percent"`
	UserPercent   float64 `json:"userPercent"`
	SystemPercent float64 `json:"systemPercent"`
	IdlePercent   float64 `json:"idlePercent"`
}

// HostCPUMetrics holds host-collected CPU utilization metrics.
type HostCPUMetrics struct {
	Percent       *float64        `json:"percent,omitempty"`
	UserPercent   *float64        `json:"userPercent,omitempty"`
	SystemPercent *float64        `json:"systemPercent,omitempty"`
	IdlePercent   *float64        `json:"idlePercent,omitempty"`
	PerCore       []HostCoreUsage `json:"perCore,omitempty"`
	Estimated     bool            `json:"estimated,omitempty"`
	LogicalCores  int             `json:"logicalCores"`
	PhysicalCores int             `json:"physicalCores,omitempty"`
	Model         string          `json:"model,omitempty"`
	LoadAvg       *[3]float64     `json:"loadAvg,omitempty"`
	Note          string          `json:"note,omitempty"`
}

// HostMemMetrics holds host-collected memory and swap metrics.
type HostMemMetrics struct {
	TotalBytes      uint64   `json:"totalBytes"`
	UsedBytes       uint64   `json:"usedBytes"`
	AvailableBytes  uint64   `json:"availableBytes"`
	Percent         *float64 `json:"percent,omitempty"`
	AppBytes        uint64   `json:"appBytes,omitempty"`
	WiredBytes      uint64   `json:"wiredBytes,omitempty"`
	CompressedBytes uint64   `json:"compressedBytes,omitempty"`
	CachedBytes     uint64   `json:"cachedBytes,omitempty"`
	SwapTotalBytes  uint64   `json:"swapTotalBytes,omitempty"`
	SwapUsedBytes   uint64   `json:"swapUsedBytes,omitempty"`
	Source          string   `json:"source,omitempty"`
	Error           string   `json:"error,omitempty"`
}

// HostDiskMetrics holds host-collected filesystem usage metrics.
type HostDiskMetrics struct {
	Path           string   `json:"path"`
	TotalBytes     uint64   `json:"totalBytes,omitempty"`
	UsedBytes      uint64   `json:"usedBytes,omitempty"`
	AvailableBytes uint64   `json:"availableBytes,omitempty"`
	FreeBytes      uint64   `json:"freeBytes,omitempty"`
	Percent        *float64 `json:"percent,omitempty"`
	Error          string   `json:"error,omitempty"`
}

// HostProcessMetrics holds sanitized top process CPU and memory metrics.
type HostProcessMetrics struct {
	PID        int     `json:"pid"`
	Name       string  `json:"name"`
	CPUPercent float64 `json:"cpuPercent"`
	MemPercent float64 `json:"memPercent"`
	MemBytes   uint64  `json:"memBytes"`
}

// HostMetrics carries a host-collected system metrics snapshot (host.metrics.v1)
// when the plugin declares the system.metrics permission.
type HostMetrics struct {
	Timestamp string               `json:"timestamp"`
	Platform  string               `json:"platform"`
	Hostname  string               `json:"hostname,omitempty"`
	Target    string               `json:"target,omitempty"`
	Remote    bool                 `json:"remote,omitempty"`
	CPU       HostCPUMetrics       `json:"cpu"`
	Memory    HostMemMetrics       `json:"memory"`
	Disks     []HostDiskMetrics    `json:"disks,omitempty"`
	TopCPU    []HostProcessMetrics `json:"topCpu,omitempty"`
	TopMemory []HostProcessMetrics `json:"topMemory,omitempty"`
}

// CallContext carries per-invocation immutable copies of capabilities, settings,
// workspace context, document snapshot, terminals metadata, inline completion
// context, host metrics, and optional SSH network proxy URL.
type CallContext struct {
	Command          string
	Capabilities     map[string]bool
	Workspace        *WorkspaceContext
	Document         *Document
	Settings         map[string]any
	Terminals        []TerminalInfo
	InlineCompletion *InlineCompletionContext
	HostMetrics      *HostMetrics
	HostMetricsError string
	NetworkProxy     string
	ManualRefresh    bool
}

// HasCapability reports whether the host advertised capability cap during initialize.
func (c *CallContext) HasCapability(cap string) bool {
	if c == nil || c.Capabilities == nil {
		return false
	}
	return c.Capabilities[cap]
}

// HasAllCapabilities reports whether the host advertised every listed capability.
func (c *CallContext) HasAllCapabilities(caps ...string) bool {
	for _, cap := range caps {
		if !c.HasCapability(cap) {
			return false
		}
	}
	return true
}

// StringSetting returns a string setting value or fallback if absent.
// If the setting exists with a non-string type, ok is false.
func (c *CallContext) StringSetting(id, fallback string) (string, bool) {
	if c == nil || c.Settings == nil {
		return fallback, true
	}
	raw, exists := c.Settings[id]
	if !exists || raw == nil {
		return fallback, true
	}
	s, ok := raw.(string)
	if !ok {
		return "", false
	}
	return s, true
}

// IntSetting returns an exact integer setting value or fallback if absent.
// Booleans, strings, and non-integer numbers return ok=false.
func (c *CallContext) IntSetting(id string, fallback int) (int, bool) {
	if c == nil || c.Settings == nil {
		return fallback, true
	}
	raw, exists := c.Settings[id]
	if !exists || raw == nil {
		return fallback, true
	}
	switch v := raw.(type) {
	case int:
		return v, true
	case int64:
		return int(v), true
	case json.Number:
		if n, err := strconv.ParseInt(v.String(), 10, 64); err == nil {
			return int(n), true
		}
		return 0, false
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || math.Trunc(v) != v {
			return 0, false
		}
		return int(v), true
	default:
		return 0, false
	}
}
