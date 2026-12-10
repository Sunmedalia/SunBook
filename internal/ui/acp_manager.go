package ui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	stdpath "path"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"sunbook/internal/acp"
	"sunbook/internal/agent/harness"
	"sunbook/internal/agent/llm"
	"sunbook/internal/agent/skills"
	"sunbook/internal/agent/tools"
	"sunbook/internal/config"
	"sunbook/internal/editor"
	"sunbook/internal/review"
	"sunbook/internal/terminal"
	"sunbook/internal/text"
	"sunbook/internal/workspace"
)

const (
	acpRenderDebounce       = 66 * time.Millisecond
	acpAnimTickInterval     = 220 * time.Millisecond
	acpDefaultPermTimeout   = 10 * time.Minute
	acpMaxTranscriptBytes   = 8 << 20 // 8 MiB soft transcript memory cap
	acpDefaultTermOutLimit  = 256 * 1024
	acpMinPanelWidth        = 32
	acpDefaultPanelWidthPct = 38
	acpMaxInputHistory      = 50
)

// acpCancelAckTimeout is the maximum time to wait for an ACP agent to conclude
// an in-flight session/prompt RPC after sending session/cancel before tearing
// down the unresponsive session (var so tests can tighten it).
var acpCancelAckTimeout = 5 * time.Second

type acpBlockKind uint8

const (
	acpBlockUser acpBlockKind = iota
	acpBlockThought
	acpBlockAssistant
	acpBlockPlan
	acpBlockToolCall
	acpBlockSystem
)

type acpTranscriptBlock struct {
	ID               string
	Kind             acpBlockKind
	MessageID        string
	ToolCallID       string
	ToolName         string
	Title            string
	ToolKind         string
	Status           string // "pending" | "in_progress" | "completed" | "failed"
	Text             strings.Builder
	Chips            []string
	Plan             []acp.PlanEntry
	Locations        []acp.ToolCallLocation
	DiffPaths        []string
	DiffAdded        int
	DiffRem          int
	TermID           string
	TermTail         string
	RawInput         json.RawMessage
	ArgSummary       string
	SpillPath        string
	MCPServer        string
	SubagentRole     string
	SystemKind       string // "info" | "notice" | "error" | "checkpoint" | "compaction" | "skill" | "mcp"
	Model            string
	Usage            *llm.Usage
	CreatedAt        time.Time
	StartedAt        time.Time
	FinishedAt       time.Time
	DurationMs       int64
	Streaming        bool
	UserToggled      bool
	RedactedThinking bool
	Intermediate     bool
	HasPriorProcess  bool
	IsError          bool
	Collapsed        bool
	Rev              uint64

	// Incremental render cache (recomputed only when Rev/Width/ThemeSeq changes).
	cachedWidth    int
	cachedThemeSeq int
	cachedRev      uint64
	cachedLines    []markdownLine
}

type acpContextChip struct {
	Kind     string // "file" | "selection" | "diagnostics" | "skill" | "mcp_resource"
	Path     string // absolute path for file chips, or URI for mcp_resource
	ServerID string // MCP server ID for mcp_resource chips
	SkillID  string // skill ID for skill chips
	Label    string
	Pinned   bool // true when explicitly added via @mention or Skills UI
}

type acpMentionItem struct {
	Kind     string // "file" | "selection" | "diagnostics" | "skill" | "mcp_resource" | "slash" | "mcp_prompt"
	Badge    string // "FILE" | "CTX" | "SKILL" | "MCP" | "CMD" | "PROMPT"
	Label    string
	Detail   string
	Value    string
	ServerID string
}

type acpChipHit struct {
	X0, X1 int
	Y      int
	Chip   acpContextChip
}

type acpBlockHit struct {
	Y0, Y1 int
	Block  *acpTranscriptBlock
	Action string // "toggle" | "review" | "jump" | "inspect" | "checkpoint" | "select"
	Path   string
	Line   int
}

type acpQuickPillHit struct {
	X0, X1  int
	Y       int
	Command string
	Hint    string
}

type acpManagedTerminal struct {
	id        string
	sessionID string
	sess      *terminal.Session
	limit     int
	mu        sync.Mutex
	out       bytes.Buffer
	truncated bool
	exited    bool
	exitCode  int
	exitDone  chan struct{}
	closeOnce sync.Once
}

func (t *acpManagedTerminal) appendOutput(p []byte) {
	if len(p) == 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.limit <= 0 {
		t.limit = acpDefaultTermOutLimit
	}
	if t.out.Len()+len(p) > t.limit {
		t.truncated = true
		combined := append(t.out.Bytes(), p...)
		if len(combined) > t.limit {
			combined = combined[len(combined)-t.limit:]
		}
		t.out.Reset()
		t.out.Write(combined)
		return
	}
	t.out.Write(p)
}

func (t *acpManagedTerminal) markExited(code int) {
	t.mu.Lock()
	if !t.exited {
		t.exited = true
		t.exitCode = code
		close(t.exitDone)
	}
	t.mu.Unlock()
}

func (t *acpManagedTerminal) snapshot() acp.TerminalOutputResult {
	t.mu.Lock()
	defer t.mu.Unlock()
	res := acp.TerminalOutputResult{
		Output:    t.out.String(),
		Truncated: t.truncated,
	}
	if t.exited {
		code := t.exitCode
		res.ExitStatus = &acp.TerminalExitStatus{ExitCode: &code}
	}
	return res
}

func (t *acpManagedTerminal) kill() {
	t.closeOnce.Do(func() {
		if t.sess != nil {
			t.sess.Close()
		}
		t.markExited(-1)
	})
}

type acpState struct {
	open      bool
	maximized bool
	width     int // user-adjusted width in columns (0 = auto percentage)

	// Layout rects computed every frame by layoutACPPanel.
	panelRect    rect
	dividerRect  rect
	headerRect   rect
	bodyRect     rect
	activityRect rect
	composerRect rect
	inputRect    rect

	// Connection & ACP / Native Agent session state.
	agentID          string
	agentName        string
	agentCfg         config.AgentConfig
	client           *acp.Client
	nativeSession    *harness.Session
	nativeProviderID string
	nativeModel      string
	nativeUsage      llm.Usage
	nativeLastPrompt int
	nativeCtxWindow  int
	// nativeHost is the host bridge snapshot (root/backend/read-only) bound to
	// nativeSession; nativeConfigStale is non-empty when a config hot reload
	// changed the active provider/model/endpoint/key and the session must be
	// rebuilt before the next prompt.
	nativeHost            *uiAgentHost
	nativeCtx             context.Context
	nativeCancel          context.CancelFunc
	nativeConfigStale     string
	nativeFingerprint     string
	mcpStatuses           []tools.MCPServerStatus
	mcpAppliedRev         uint64
	mcpWorkspaceCache     []config.DiscoveredMCPServer
	mcpWorkspaceCacheRoot string
	mcpWorkspaceCacheRO   bool
	mcpWorkspaceLoaded    bool
	mcpWorkspaceLoading   bool
	mcpWorkspaceSeq       uint64
	skillsCache           []skills.Skill
	skillsCacheLoaded     bool
	state                 acp.SessionState
	sessionID             string
	lastSessionID         string
	sessionLoading        bool
	loadingSessionID      string
	loadSeq               uint64
	viewingSnapshot       bool
	snapshotTitle         string
	deletedSessionID      string
	pendingResumeSnapshot *acp.SessionRecord
	modes                 *acp.SessionModeState
	models                *acp.SessionModelState
	configOptions         []acp.SessionConfigOption
	availableCommands     []acp.AvailableCommand
	lastError             string
	stderrTail            string
	connectSeq            uint64
	turnSeq               uint64
	turnCancel            context.CancelFunc
	cancelTimer           *time.Timer
	turnActive            bool
	turnStartedAt         time.Time
	animFrame             int
	lastAnimTick          time.Time

	// Approval policy memory & FIFO permission queue.
	approvals     *acp.ApprovalMemory
	permQueue     *acp.PermissionQueue
	permMinimized bool
	permSelected  int
	permBodyTop   int
	permOverlayR  rect
	execPermMu    sync.Mutex
	execApproved  map[string]time.Time // short-lived tokens for execute approvals to avoid double prompts

	// Client-hosted terminals for ACP terminal/* requests.
	termMu  sync.Mutex
	termSeq atomic.Uint64
	terms   map[string]*acpManagedTerminal

	// Transcript & incremental rendering.
	blocks         []*acpTranscriptBlock
	blockSeq       uint64
	transcriptSize int
	scrollTop      int
	autoFollow     bool
	selectedBlock  int
	renderDue      time.Time
	totalLines     int
	renderedLines  []markdownLine
	renderedWidth  int
	renderedSig    uint64
	renderedSeq    uint64
	pendingClick   *acpBlockHit
	blockHits      []acpBlockHit
	chipHits       []acpChipHit
	quickHits      []acpQuickPillHit

	// Composer & context attachment state.
	input             string
	inputCursor       int
	inputScroll       int
	inputHistory      []string
	historyIdx        int
	historyDraft      string
	attachActiveFile  bool
	attachSelection   bool
	attachDiagnostics bool
	pinnedChips       []acpContextChip
	mentionOpen       bool
	mentionTrigger    byte // '@' or '/'
	mentionStart      int
	mentionQuery      string
	mentionItems      []acpMentionItem
	mentionSelected   int
	mentionTop        int
	mentionRect       rect
	dropdown          *acpDropdownMenu
}

func (a *App) ensureACP() *acpState {
	if a.acp == nil {
		autoCtx := a.cfg.AgentReview.EffectiveAutoAttachContext()
		a.acp = &acpState{
			state:             acp.StateStopped,
			approvals:         acp.NewApprovalMemory(),
			permQueue:         acp.NewPermissionQueue(),
			execApproved:      make(map[string]time.Time),
			terms:             make(map[string]*acpManagedTerminal),
			autoFollow:        true,
			selectedBlock:     -1,
			historyIdx:        -1,
			attachActiveFile:  autoCtx,
			attachSelection:   autoCtx,
			attachDiagnostics: false,
		}
		a.acp.agentID, a.acp.agentName, a.acp.agentCfg = a.resolveInitialAgent()
		if isNativeAgentID(a.acp.agentID) {
			a.acp.modes = harness.AvailableModes(a.cfg.NativeAgent.EffectiveMode())
			a.acp.availableCommands = harness.AvailableCommands()
			a.syncNativeAgentIdleMetadata()
		}
	}
	return a.acp
}

// syncNativeAgentIdleMetadata populates model, provider, and context window display
// metadata on a.acp when Native Agent is selected even before the first turn starts.
func (a *App) syncNativeAgentIdleMetadata() {
	if a.acp == nil || !isNativeAgentID(a.acp.agentID) {
		return
	}
	na := a.cfg.NativeAgent
	if len(na.Providers) == 0 {
		na.Providers = config.DefaultNativeAgentProviders()
	}
	pid, pcfg, model := config.ResolveActiveNativeProvider(na, a.cfg.AgentSecrets)
	a.acp.nativeProviderID = pid
	a.acp.nativeModel = model
	if model != "" {
		a.acp.nativeCtxWindow = llm.ResolveModelInfoWithOverrides(model, pcfg, na.ContextWindow, na.MaxOutputTokens).ContextWindow
	}
}

func (a *App) resolveInitialAgent() (string, string, config.AgentConfig) {
	if a.cfg.DefaultAgent == config.NativeAgentID && a.cfg.NativeAgent.IsEnabled() {
		return config.NativeAgentID, "SunBook Native", config.AgentConfig{}
	}
	agents := a.cfg.Agents
	if len(agents) == 0 {
		agents = config.DefaultAgents()
	}
	if id := a.cfg.DefaultAgent; id != "" {
		if ag, ok := agents[id]; ok && !ag.Disabled && ag.Command != "" {
			return id, ag.EffectiveName(id), ag
		}
	}
	if a.cfg.NativeAgent.IsEnabled() {
		return config.NativeAgentID, "SunBook Native", config.AgentConfig{}
	}
	resolved := acp.ResolveAgents(agents)
	if len(resolved) > 0 {
		return resolved[0].ID, resolved[0].Name, resolved[0].Config
	}
	return "", "", config.AgentConfig{}
}

// acpPendingPermissionCount returns the total number of queued Agent permission requests across all lanes.
func (a *App) acpPendingPermissionCount() int {
	total := 0
	for _, l := range a.allACPLanes() {
		total += acpLanePendingPermCount(l.ACP)
	}
	return total
}

// acpActiveCount returns the number of currently active ACP/Native Agent lanes.
func (a *App) acpActiveCount() int {
	n := 0
	for _, l := range a.allACPLanes() {
		if l.ACP != nil && l.ACP.state.Active() {
			n++
		}
	}
	return n
}

// acpBusy reports whether any agent lane has an active turn or pending permission request.
func (a *App) acpBusy() bool {
	if a.acpPendingPermissionCount() > 0 {
		return true
	}
	for _, l := range a.allACPLanes() {
		if l.ACP != nil && l.ACP.state.Busy() {
			return true
		}
	}
	return false
}

func (a *App) toggleACPPanel() {
	st := a.ensureACP()
	if st.open {
		if a.focus == "acp" || a.focus == "acpInput" {
			st.open = false
			st.maximized = false
			a.closeACPDropdown()
			a.focus = a.activeEditorPaneFocus()
			a.invalidate()
			return
		}
		a.focus = "acpInput"
		a.invalidate()
		return
	}
	if a.readOnly {
		a.notify("Read-Only workspace · trust folder to start ACP coding agents")
		a.promptTrustFolder(a.root, true)
		return
	}
	st.open = true
	a.focus = "acpInput"
	a.invalidate()
}

func (a *App) openACPPanel() {
	if a.readOnly {
		a.notify("Read-Only workspace · trust folder to use ACP coding agents")
		a.promptTrustFolder(a.root, true)
		return
	}
	st := a.ensureACP()
	st.open = true
	a.focus = "acpInput"
	a.invalidate()
}

func (a *App) closeACPPanel() {
	if a.acp == nil {
		return
	}
	a.acp.open = false
	a.acp.maximized = false
	a.acp.mentionOpen = false
	a.acp.pendingClick = nil
	a.clearACPCopySelection()
	a.closeACPDropdown()
	if a.focus == "acp" || a.focus == "acpInput" {
		a.focus = a.activeEditorPaneFocus()
	}
	a.invalidate()
}

func (a *App) chooseACPAgent() {
	if a.readOnly {
		a.promptTrustFolder(a.root, true)
		return
	}
	st := a.ensureACP()
	ws := a.workspace()
	agents := a.cfg.Agents
	if len(agents) == 0 {
		agents = config.DefaultAgents()
	}
	a.notify("Probing available ACP agents…")
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, 4*time.Second)
		defer cancel()
		probed := acp.ProbeAgents(ctx, agents, ws.LookPath)
		a.post(func() {
			a.message = ""
			items := make([]item, 0, len(probed)+2)
			if a.cfg.NativeAgent.IsEnabled() {
				pid, pcfg, mod := config.ResolveActiveNativeProvider(a.cfg.NativeAgent, a.cfg.AgentSecrets)
				nLabel := "SunBook Native (Built-in)"
				if st.agentID == config.NativeAgentID {
					nLabel += " (selected)"
				}
				nDetail := "Built-in Go Harness · LSP/AST/Hashline/Checkpoints"
				if pid != "" && mod != "" {
					_, ksrc := config.ResolveProviderAPIKey(pid, pcfg, a.cfg.AgentSecrets)
					kinfo := "configure API key"
					if ksrc != "" {
						kinfo = ksrc
					} else if pid == "ollama" {
						kinfo = "local"
					}
					nDetail = fmt.Sprintf("%s / %s · %s", pcfg.EffectiveName(pid), mod, kinfo)
				}
				items = append(items, item{
					Label:  nLabel,
					Detail: nDetail,
					Action: func() {
						a.selectACPAgent(config.NativeAgentID, "SunBook Native", config.AgentConfig{})
					},
				})
				items = append(items, item{
					Label:  "Configure SunBook Native Agent…",
					Detail: "Provider, Model, API Key (0600), Reasoning, Sandbox & Connection Test",
					Action: a.configureNativeAgent,
				})
			}
			for _, desc := range probed {
				desc := desc
				status := "not found on PATH"
				if desc.Available {
					if desc.Launch.ViaFallback && desc.Launch.FallbackNote != "" {
						status = "auto (" + desc.Launch.FallbackNote + ")"
					} else {
						status = desc.ResolvedPath
					}
				} else if desc.Launch.InstallHint != "" {
					status = "not found · " + desc.Launch.InstallHint
				}
				label := desc.Name
				if desc.ID == st.agentID {
					label += " (selected)"
				}
				items = append(items, item{
					Label:  label,
					Detail: desc.Config.Command + " " + strings.Join(desc.Config.Args, " ") + " · " + status,
					Action: func() {
						a.selectACPAgent(desc.ID, desc.Name, desc.Config)
					},
				})
			}
			if len(items) == 0 {
				a.notify("No ACP agents configured; add entries under \"agents\" in config.json")
				return
			}
			a.setModal(&modal{
				Title:      "Select ACP Coding Agent",
				Compact:    true,
				AutoHeight: true,
				Items:      items,
				Hint:       "↑/↓ choose · Enter connects · Esc closes",
			})
		})
	}()
}

func (a *App) selectACPAgent(id, name string, cfg config.AgentConfig) {
	st := a.ensureACP()
	a.closeACPDropdown()
	if st.agentID != id {
		a.saveACPSessionSnapshot()
		a.stopACPSession(true)
		st.agentID = id
		st.agentName = name
		a.markADESessionsDirty()
		st.agentCfg = cfg
		st.blocks = nil
		st.transcriptSize = 0
		st.scrollTop = 0
		st.autoFollow = true
		if a.cfg.FilePath != "" {
			a.cfg.DefaultAgent = id
			_ = config.SaveDefaultAgent(a.cfg.FilePath, id)
		}
	}
	st.open = true
	a.focus = "acpInput"
	a.startACPSession(false)
}

func (a *App) startACPSession(resume bool) {
	if a.readOnly {
		a.notify("Read-Only workspace · trust folder before starting ACP agent")
		a.promptTrustFolder(a.root, true)
		return
	}
	st := a.ensureACP()
	if st.agentID == "" && st.agentCfg.Command == "" {
		st.agentID, st.agentName, st.agentCfg = a.resolveInitialAgent()
	}
	if isNativeAgentID(st.agentID) {
		resumeID := ""
		if resume {
			resumeID = st.lastSessionID
		}
		a.startNativeAgentSession(resumeID)
		return
	}
	if st.agentCfg.Command == "" {
		st.agentID, st.agentName, st.agentCfg = a.resolveInitialAgent()
	}
	if isNativeAgentID(st.agentID) {
		a.startNativeAgentSession("")
		return
	}
	if st.agentCfg.Command == "" {
		a.notify("No ACP agent configured")
		return
	}
	a.stopACPSession(false)

	st.connectSeq++
	seq := st.connectSeq
	st.loadSeq++
	st.state = acp.StateStarting
	st.lastError = ""
	st.stderrTail = ""
	st.sessionLoading = false
	st.loadingSessionID = ""
	st.viewingSnapshot = false
	st.snapshotTitle = ""
	st.deletedSessionID = ""
	st.modes = nil
	st.models = nil
	st.configOptions = nil
	st.availableCommands = nil
	var pendingSnap *acp.SessionRecord
	if !resume {
		st.sessionID = ""
		st.pendingResumeSnapshot = nil
	} else {
		pendingSnap = st.pendingResumeSnapshot
		st.pendingResumeSnapshot = nil
	}
	resumeID := ""
	if resume {
		resumeID = st.lastSessionID
		if resumeID != "" {
			st.sessionLoading = true
			st.loadingSessionID = resumeID
		}
	}

	lane := a.laneForACPState(st)
	root := a.root
	laneID := 0
	laneTitle := ""
	if lane != nil {
		root = lane.effectiveRoot(a.root)
		laneID = lane.ID
		laneTitle = a.laneDisplayName(lane)
	}
	ws := a.workspace()
	wsGen := a.workspaceGen
	agID, agName, agCfg := st.agentID, st.agentName, st.agentCfg
	bridge := &acpHostBridge{
		app:       a,
		targetACP: st,
		laneID:    laneID,
		laneTitle: laneTitle,
		seq:       seq,
		root:      root,
		agentName: agName,
		agentCfg:  agCfg,
	}
	opts := acp.StartOptions{
		AgentID:       agID,
		Name:          agName,
		Command:       agCfg.Command,
		Args:          append([]string(nil), agCfg.Args...),
		Env:           agCfg.Env,
		Root:          root,
		ClientVersion: "0.5.7",
		InitTimeout:   time.Duration(agCfg.EffectiveInitTimeoutSec()) * time.Second,
		Capabilities:  acp.CapabilitiesFromConfig(agCfg),
	}

	a.appendACPSystemBlock("Starting " + agName + "…")
	a.invalidate()
	a.syncDaemonState(false)

	go func() {
		resolveCtx, resolveCancel := context.WithTimeout(a.ctx, 5*time.Second)
		launch := acp.ResolveAgentLaunch(resolveCtx, agID, agCfg, ws.LookPath)
		resolveCancel()
		isRelCmd := strings.HasPrefix(agCfg.Command, "./") || strings.HasPrefix(agCfg.Command, "../")
		if !launch.Available && !isRelCmd {
			msg := fmt.Sprintf("command %q not found in $PATH", agCfg.Command)
			if launch.InstallHint != "" {
				msg += " · install: " + launch.InstallHint
			}
			a.post(func() {
				a.withACPSession(st, func() {
					if a.acp == nil || a.acp.connectSeq != seq || a.workspaceGen != wsGen {
						return
					}
					a.acp.state = acp.StateError
					a.acp.lastError = msg
					a.appendACPSystemBlock("Failed to start " + agName + ": " + msg)
					a.touchADELaneActivity(st, true)
					a.invalidate()
					a.syncDaemonState(false)
				})
			})
			return
		}
		launchOpts := opts
		if launch.Available {
			launchOpts.Command = launch.Command
			launchOpts.Args = launch.Args
			launchOpts.Env = launch.Env
			if launch.MinInitTimeout > launchOpts.InitTimeout {
				launchOpts.InitTimeout = launch.MinInitTimeout
			}
		}
		if launch.ViaFallback && launch.FallbackNote != "" {
			note := "Launching " + agName + " " + launch.FallbackNote + "…"
			a.post(func() {
				a.withACPSession(st, func() {
					if a.acp == nil || a.acp.connectSeq != seq || a.workspaceGen != wsGen {
						return
					}
					a.appendACPSystemBlock(note)
					a.invalidate()
				})
			})
		}

		client, err := ws.StartACP(a.ctx, launchOpts, bridge)
		if err != nil {
			a.post(func() {
				a.withACPSession(st, func() {
					if a.acp == nil || a.acp.connectSeq != seq || a.workspaceGen != wsGen {
						return
					}
					a.acp.state = acp.StateError
					a.acp.lastError = err.Error()
					if errors.Is(err, workspace.ErrUnsupported) {
						a.acp.lastError = "Remote sunbook-server does not support ACP yet; reconnect/update remote server"
					}
					a.appendACPSystemBlock("Failed to start " + agName + ": " + a.acp.lastError)
					a.touchADELaneActivity(st, true)
					a.invalidate()
					a.syncDaemonState(false)
				})
			})
			return
		}

		initRes := client.InitResult()
		sessCtx, cancel := context.WithTimeout(a.ctx, 15*time.Second)
		defer cancel()

		var (
			sessionID     string
			modes         *acp.SessionModeState
			models        *acp.SessionModelState
			configOptions []acp.SessionConfigOption
			sessErr       error
			loadFailedErr error
			loadedOK      bool
		)
		if resumeID != "" && initRes.AgentCapabilities.LoadSession {
			loadRes, err := client.LoadSession(sessCtx, resumeID, root, nil)
			if err == nil {
				sessionID = resumeID
				modes = loadRes.Modes
				models = loadRes.Models
				configOptions = loadRes.ConfigOptions
				loadedOK = true
			} else {
				loadFailedErr = err
			}
		}
		// If the user explicitly selected a saved local snapshot to resume and
		// session/load failed or isn't supported, keep the connected client idle
		// and present the snapshot read-only rather than silently mixing snapshot
		// text into a brand-new live session.
		snapshotOnly := !loadedOK && pendingSnap != nil && len(pendingSnap.Messages) > 0
		if sessionID == "" && !snapshotOnly {
			newRes, err := client.NewSession(sessCtx, root, nil)
			sessErr = err
			sessionID = newRes.SessionID
			modes = newRes.Modes
			models = newRes.Models
			configOptions = newRes.ConfigOptions
		}

		a.post(func() {
			a.withACPSession(st, func() {
				if a.acp == nil || a.acp.connectSeq != seq || a.workspaceGen != wsGen || a.readOnly {
					go client.Close()
					return
				}
				a.acp.sessionLoading = false
				a.acp.loadingSessionID = ""
				a.acp.client = client
				if sessErr != nil {
					if len(initRes.AuthMethods) > 0 {
						a.acp.state = acp.StateAuthRequired
						a.acp.lastError = "Authentication required: " + sessErr.Error()
						a.appendACPSystemBlock("Agent requires authentication (" + initRes.AuthMethods[0].Name + "). Use Command Palette → ACP: Authenticate.")
					} else {
						a.acp.state = acp.StateError
						a.acp.lastError = sessErr.Error()
						a.appendACPSystemBlock("Failed to create session: " + sessErr.Error())
					}
					a.touchADELaneActivity(st, true)
					a.invalidate()
					a.syncDaemonState(false)
					return
				}
				infoName := agName
				if initRes.AgentInfo != nil && initRes.AgentInfo.Title != "" {
					infoName = initRes.AgentInfo.Title
				} else if initRes.AgentInfo != nil && initRes.AgentInfo.Name != "" {
					infoName = initRes.AgentInfo.Name
				}
				a.acp.agentName = infoName
				if snapshotOnly {
					a.acp.sessionID = ""
					a.acp.lastSessionID = ""
					a.acp.viewingSnapshot = true
					a.acp.snapshotTitle = pendingSnap.Title
					a.acp.state = acp.StateReady
					a.acp.lastError = ""
					a.acp.blocks = nil
					a.restoreACPLocalTranscript(*pendingSnap)
					reason := infoName + " does not advertise session/load"
					if loadFailedErr != nil {
						reason = "session/load failed: " + loadFailedErr.Error()
					}
					a.appendACPSystemBlock(fmt.Sprintf("Viewing read-only local snapshot of %q (%s) · click New for a live chat", pendingSnap.Title, reason))
					a.invalidate()
					a.syncDaemonState(false)
					return
				}
				a.acp.viewingSnapshot = false
				a.acp.snapshotTitle = ""
				a.acp.sessionID = sessionID
				a.acp.lastSessionID = sessionID
				a.acp.modes = modes
				a.acp.models = models
				a.acp.configOptions = configOptions
				a.acp.state = acp.StateReady
				a.acp.lastError = ""
				if loadedOK && pendingSnap != nil && len(pendingSnap.Messages) > 0 {
					hasReplayed := false
					for _, b := range a.acp.blocks {
						if b.Kind == acpBlockUser || b.Kind == acpBlockAssistant {
							hasReplayed = true
							break
						}
					}
					if !hasReplayed {
						a.restoreACPLocalTranscript(*pendingSnap)
					}
				}
				msg := fmt.Sprintf("Connected to %s (session %s)", infoName, shortID(sessionID))
				if loadedOK {
					msg = fmt.Sprintf("Resumed %s session %s", infoName, shortID(sessionID))
				} else if wsKey, histDir := a.acpHistoryPaths(); histDir != "" {
					if saved, err := acp.ListSessionRecords(histDir, wsKey, agID, 50); err == nil && len(saved) > 0 {
						msg += fmt.Sprintf(" · %d saved in History", len(saved))
					}
				}
				a.appendACPSystemBlock(msg)
				a.touchADELaneActivity(st, false)
				a.invalidate()
				a.syncDaemonState(false)
			})
		})
	}()
}

// stopACPSession tears down the active ACP subprocess, cancels any in-flight prompt
// and queued permission requests, and releases all client-hosted ACP terminals.
func (a *App) stopACPSession(clearSessionID bool) {
	a.stopACPSessionInternal(clearSessionID, false)
}

// stopACPSessionSync tears down the active ACP subprocess synchronously so
// process-group termination completes before App.Close exits.
func (a *App) stopACPSessionSync(clearSessionID bool) {
	a.stopACPSessionInternal(clearSessionID, true)
}

func (a *App) stopACPSessionInternal(clearSessionID, syncClose bool) {
	if a.acp == nil {
		return
	}
	st := a.acp
	st.connectSeq++
	st.turnSeq++
	st.loadSeq++
	st.sessionLoading = false
	st.loadingSessionID = ""
	st.viewingSnapshot = false
	st.snapshotTitle = ""
	st.deletedSessionID = ""
	st.pendingResumeSnapshot = nil
	if st.cancelTimer != nil {
		st.cancelTimer.Stop()
		st.cancelTimer = nil
	}
	if st.turnCancel != nil {
		st.turnCancel()
		st.turnCancel = nil
	}
	if st.nativeCancel != nil {
		st.nativeCancel()
		st.nativeCancel = nil
	}
	st.nativeCtx = nil
	st.turnActive = false
	if st.permQueue != nil {
		st.permQueue.CancelAll()
	}
	if lane := a.laneForACPState(st); lane != nil {
		a.removeAllADEPermissionsForLane(lane.ID)
	}
	if st.nativeSession != nil {
		// Cancel the in-flight native turn first; the session is then closed and
		// released below together with approvals, exec grants, terminals, and
		// state so a native stop tears down exactly like an ACP stop.
		st.nativeSession.Cancel()
	}
	st.nativeHost = nil
	st.nativeConfigStale = ""
	st.mcpAppliedRev = 0
	if st.approvals != nil {
		st.approvals.Reset()
	}
	st.execPermMu.Lock()
	clear(st.execApproved)
	st.execPermMu.Unlock()
	st.permMinimized = false
	a.closeACPDropdown()
	a.releaseAllACPTerminals()
	if st.nativeSession != nil {
		ns := st.nativeSession
		st.nativeSession = nil
		if syncClose {
			ns.Close()
		} else {
			go ns.Close()
		}
	}
	if st.client != nil {
		cl := st.client
		st.client = nil
		if syncClose {
			cl.Close()
		} else {
			go cl.Close()
		}
	}
	st.state = acp.StateStopped
	if clearSessionID {
		st.sessionID = ""
		st.lastSessionID = ""
	}
	a.syncDaemonState(false)
}

// resetACPWorkspaceState clears workspace-scoped transcript, chips, modes, and
// panel state when switching workspaces.
func (a *App) resetACPWorkspaceState() {
	if a.acp == nil {
		return
	}
	st := a.acp
	st.open = false
	st.maximized = false
	st.blocks = nil
	st.transcriptSize = 0
	st.scrollTop = 0
	st.autoFollow = true
	st.selectedBlock = -1
	st.blockHits = nil
	st.chipHits = nil
	st.quickHits = nil
	st.renderedLines = nil
	st.renderedWidth = 0
	st.renderedSig = 0
	st.renderedSeq++
	st.pendingClick = nil
	a.clearACPCopySelection()
	st.activityRect = rect{}
	st.mcpStatuses = nil
	st.mcpAppliedRev = 0
	st.mcpWorkspaceCache = nil
	st.mcpWorkspaceCacheRoot = ""
	st.mcpWorkspaceCacheRO = false
	st.mcpWorkspaceLoaded = false
	st.mcpWorkspaceLoading = false
	st.mcpWorkspaceSeq++
	st.skillsCache = nil
	st.skillsCacheLoaded = false
	st.input = ""
	st.inputCursor = 0
	st.inputScroll = 0
	st.historyIdx = -1
	st.historyDraft = ""
	st.pinnedChips = nil
	st.mentionOpen = false
	st.mentionItems = nil
	st.mentionTop = 0
	a.closeACPDropdown()
	st.modes = nil
	st.models = nil
	st.configOptions = nil
	st.availableCommands = nil
	st.sessionLoading = false
	st.loadingSessionID = ""
	st.viewingSnapshot = false
	st.snapshotTitle = ""
	st.deletedSessionID = ""
	st.pendingResumeSnapshot = nil
	st.lastError = ""
	st.stderrTail = ""
	if a.focus == "acp" || a.focus == "acpInput" {
		a.focus = a.activeEditorPaneFocus()
	}
}

// restartACPSession restarts the active ACP agent and attempts session/load when
// a previous session ID is available and supported by the agent.
func (a *App) restartACPSession() {
	if a.readOnly {
		a.promptTrustFolder(a.root, true)
		return
	}
	st := a.ensureACP()
	st.open = true
	a.startACPSession(st.lastSessionID != "")
}

func (a *App) releaseAllACPTerminals() {
	if a.acp == nil {
		return
	}
	a.acp.termMu.Lock()
	terms := a.acp.terms
	a.acp.terms = make(map[string]*acpManagedTerminal)
	a.acp.termMu.Unlock()
	for _, t := range terms {
		t.kill()
	}
}

func (a *App) newACPSession() {
	if a.readOnly {
		a.promptTrustFolder(a.root, true)
		return
	}
	st := a.ensureACP()
	a.saveACPSessionSnapshot()
	a.markADESessionsDirty()
	st.loadSeq++
	st.sessionLoading = false
	st.loadingSessionID = ""
	st.viewingSnapshot = false
	st.snapshotTitle = ""
	st.deletedSessionID = ""
	st.pendingResumeSnapshot = nil
	st.blocks = nil
	st.transcriptSize = 0
	st.scrollTop = 0
	st.autoFollow = true
	st.lastSessionID = ""
	if isNativeAgentID(st.agentID) {
		a.startNativeAgentSession("")
		return
	}
	if st.client == nil || !st.state.Active() {
		a.startACPSession(false)
		return
	}
	if st.turnActive {
		a.cancelACPTurn()
	}
	st.approvals.Reset()
	cl := st.client
	seq := st.connectSeq
	root := a.root
	if lane := a.laneForACPState(st); lane != nil {
		root = lane.effectiveRoot(a.root)
	}
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, 15*time.Second)
		defer cancel()
		res, err := cl.NewSession(ctx, root, nil)
		a.post(func() {
			a.withACPSession(st, func() {
				if a.acp == nil || a.acp.connectSeq != seq {
					return
				}
				if err != nil {
					a.acp.lastError = err.Error()
					a.appendACPSystemBlock("New session failed: " + err.Error())
					a.touchADELaneActivity(st, true)
					a.invalidate()
					return
				}
				a.acp.sessionID = res.SessionID
				a.acp.lastSessionID = res.SessionID
				a.acp.modes = res.Modes
				a.acp.models = res.Models
				a.acp.configOptions = res.ConfigOptions
				a.acp.state = acp.StateReady
				a.appendACPSystemBlock("Started new session " + shortID(res.SessionID))
				a.invalidate()
			})
		})
	}()
}

func (a *App) sendACPPrompt() {
	a.sendACPPromptMode(false)
}

// sendACPFollowUp sends the composer text as a queued follow-up (Alt+Enter)
// when the built-in Native Agent is mid-turn; otherwise it behaves like Enter.
func (a *App) sendACPFollowUp() {
	a.sendACPPromptMode(true)
}

func (a *App) sendACPPromptMode(followUp bool) {
	if a.readOnly {
		a.promptTrustFolder(a.root, true)
		return
	}
	st := a.ensureACP()
	promptText := strings.TrimSpace(st.input)
	if promptText == "" {
		return
	}
	if isNativeAgentID(st.agentID) && st.client == nil {
		a.sendNativeAgentPromptMode(promptText, followUp)
		return
	}
	if st.sessionLoading || st.state == acp.StateStarting || st.state == acp.StateInitializing {
		a.notify("ACP session is still loading… please wait")
		return
	}
	if st.viewingSnapshot {
		a.notify("Viewing read-only transcript snapshot · click New or History to start/resume a live session")
		return
	}
	if st.state == acp.StateAuthRequired {
		a.authenticateACPAgent()
		return
	}
	if st.client == nil || st.sessionID == "" || st.state == acp.StateStopped || st.state == acp.StateError {
		a.startACPSession(st.lastSessionID != "")
		a.notify("Starting " + st.agentName + "… press Enter again once connected")
		return
	}
	if st.turnActive || st.state == acp.StateCancelling {
		if st.state == acp.StateCancelling {
			a.notify("Waiting for agent to finish cancelling previous turn…")
		} else {
			a.notify("Agent is already running; press Esc or Stop to cancel the current turn")
		}
		return
	}

	embedded := st.client.InitResult().AgentCapabilities.PromptCapabilities.EmbeddedContext
	blocks, chipLabels := a.collectACPContextBlocks(promptText, embedded)

	st.input = ""
	st.inputCursor = 0
	st.inputScroll = 0
	st.mentionOpen = false
	st.pinnedChips = nil
	st.autoFollow = true

	a.pushACPInputHistory(promptText)
	a.appendACPUserBlock(promptText, chipLabels)
	a.saveACPSessionSnapshot()
	st.turnSeq++
	turnSeq := st.turnSeq
	turnCtx, cancel := context.WithCancel(a.ctx)
	st.turnCancel = cancel
	st.turnActive = true
	st.turnStartedAt = time.Now()
	st.state = acp.StatePrompting
	st.lastError = ""
	a.onACPTurnStarted(st.agentName, fmt.Sprintf("turn-%d", turnSeq))
	a.invalidate()
	a.syncDaemonState(false)

	cl := st.client
	sid := st.sessionID
	connSeq := st.connectSeq
	go func() {
		defer cancel()
		res, err := cl.Prompt(turnCtx, sid, blocks)
		a.post(func() {
			a.withACPSession(st, func() {
				if a.acp == nil || a.acp.connectSeq != connSeq || a.acp.turnSeq != turnSeq {
					return
				}
				if a.acp.cancelTimer != nil {
					a.acp.cancelTimer.Stop()
					a.acp.cancelTimer = nil
				}
				wasCancelling := a.acp.state == acp.StateCancelling
				a.acp.turnActive = false
				a.acp.turnCancel = nil
				a.finalizeStreamingThoughts()
				a.finalizeStreamingAssistants()
				if err != nil {
					if wasCancelling || errors.Is(err, context.Canceled) {
						a.acp.state = acp.StateReady
						a.appendACPSystemBlock("Turn cancelled")
					} else {
						a.acp.state = acp.StateReady
						a.acp.lastError = err.Error()
						a.appendACPSystemBlock("Prompt error: " + err.Error())
					}
				} else {
					a.acp.state = acp.StateReady
					if res.StopReason != "" && res.StopReason != acp.StopReasonEndTurn {
						a.appendACPSystemBlock("Stopped: " + res.StopReason)
					}
				}
				a.touchADELaneActivity(st, true)
				a.onACPTurnFinished(a.acp.agentName)
				a.saveACPSessionSnapshot()
				a.markADESessionsDirty()
				a.invalidate()
				a.syncDaemonState(false)
			})
		})
	}()
}

func (a *App) cancelACPTurn() {
	if a.acp == nil || !a.acp.turnActive {
		return
	}
	st := a.acp
	if st.state == acp.StateCancelling {
		return
	}
	st.state = acp.StateCancelling
	if st.permQueue != nil {
		st.permQueue.CancelAll()
	}
	if lane := a.laneForACPState(st); lane != nil {
		a.removeAllADEPermissionsForLane(lane.ID)
	}
	if st.nativeSession != nil {
		st.nativeSession.Cancel()
		if st.turnCancel != nil {
			st.turnCancel()
		}
		a.invalidate()
		a.syncDaemonState(false)
		return
	}
	if st.client != nil && st.sessionID != "" {
		cl, sid := st.client, st.sessionID
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = cl.Cancel(ctx, sid)
		}()
	}
	// Per ACP v1 cancellation semantics, remain in StateCancelling with turnActive=true
	// until the original session/prompt RPC returns. If the agent fails to acknowledge
	// cancellation within acpCancelAckTimeout, tear down the session so a new turn
	// cannot race stale updates on the same connection.
	connSeq := st.connectSeq
	turnSeq := st.turnSeq
	if st.cancelTimer != nil {
		st.cancelTimer.Stop()
	}
	st.cancelTimer = time.AfterFunc(acpCancelAckTimeout, func() {
		a.post(func() {
			a.withACPSession(st, func() {
				if a.acp == nil || a.acp.connectSeq != connSeq || a.acp.turnSeq != turnSeq || !a.acp.turnActive || a.acp.state != acp.StateCancelling {
					return
				}
				a.acp.cancelTimer = nil
				a.stopACPSession(false)
				a.acp.state = acp.StateError
				a.acp.lastError = "Agent did not confirm cancel in time; session disconnected"
				a.appendACPSystemBlock("Cancel timed out · session disconnected; reconnect to send a new prompt")
				a.touchADELaneActivity(st, true)
				a.invalidate()
				a.syncDaemonState(false)
			})
		})
	})
	a.invalidate()
	a.syncDaemonState(false)
}

func (a *App) chooseACPMode() {
	if a.acp == nil || a.acp.modes == nil || len(a.acp.modes.AvailableModes) == 0 {
		a.notify("Active agent does not advertise switchable modes")
		return
	}
	if a.acp.client == nil && a.acp.nativeSession == nil && !isNativeAgentID(a.acp.agentID) {
		a.notify("Active agent does not advertise switchable modes")
		return
	}
	st := a.acp
	items := make([]item, 0, len(st.modes.AvailableModes))
	for _, m := range st.modes.AvailableModes {
		m := m
		lbl := m.Name
		if m.ID == st.modes.CurrentModeID {
			lbl += " (active)"
		}
		items = append(items, item{
			Label:  lbl,
			Detail: m.Description,
			Action: func() {
				a.applyACPModeChoice(m.ID, m.Name)
			},
		})
	}
	a.setModal(&modal{
		Title:      "Agent Session Mode",
		Compact:    true,
		AutoHeight: true,
		Items:      items,
		Hint:       "↑/↓ choose · Enter switches mode · Esc closes",
	})
}

// chooseACPConfigOption opens a picker for all session config options (Model,
// Reasoning Effort, Approval Mode, etc.) advertised by an external ACP agent.
func (a *App) chooseACPConfigOption() {
	if a.acp == nil || a.acp.client == nil || a.acp.sessionID == "" {
		a.notify("Connect an external ACP agent session first")
		return
	}
	st := a.acp
	var items []item
	hasModelCfg := false
	for _, opt := range st.configOptions {
		opt := opt
		if strings.EqualFold(opt.Category, "model") || strings.EqualFold(opt.ID, "model") {
			hasModelCfg = true
		}
		if len(opt.Options) == 0 {
			continue
		}
		name := opt.Name
		if name == "" {
			name = opt.ID
		}
		items = append(items, item{
			Label:  name + ": " + opt.EffectiveValueLabel(),
			Detail: opt.Description,
			Action: func() {
				a.chooseACPConfigOptionValues(opt)
			},
		})
	}
	if !hasModelCfg && st.models != nil && len(st.models.AvailableModels) > 0 {
		cur := st.models.CurrentModelID
		for _, m := range st.models.AvailableModels {
			if m.ModelID == cur && m.Name != "" {
				cur = m.Name
				break
			}
		}
		items = append(items, item{
			Label:  "Model: " + cur,
			Detail: "Switch active ACP session model",
			Action: func() {
				var mItems []item
				for _, m := range st.models.AvailableModels {
					m := m
					lbl := m.Name
					if lbl == "" {
						lbl = m.ModelID
					}
					if m.ModelID == st.models.CurrentModelID {
						lbl += " (active)"
					}
					mItems = append(mItems, item{
						Label:  lbl,
						Detail: m.Description,
						Action: func() { a.applyACPModelChoice(m.ModelID, m.Name) },
					})
				}
				a.setModal(&modal{
					Title:      "ACP Model · " + st.agentName,
					Compact:    true,
					AutoHeight: true,
					Items:      mItems,
					Hint:       "Enter selects model · Esc closes",
				})
			},
		})
	}
	if len(items) == 0 {
		a.notify(st.agentName + " did not advertise configurable session options")
		return
	}
	a.setModal(&modal{
		Title:      "ACP Session Options · " + st.agentName,
		Compact:    true,
		AutoHeight: true,
		Items:      items,
		Hint:       "Enter configures option · Esc closes",
	})
}

func (a *App) chooseACPConfigOptionValues(opt acp.SessionConfigOption) {
	name := opt.Name
	if name == "" {
		name = opt.ID
	}
	items := make([]item, 0, len(opt.Options))
	selected := 0
	for i, val := range opt.Options {
		val := val
		lbl := val.Name
		if lbl == "" {
			lbl = val.Value
		}
		if val.Value == opt.CurrentValue {
			lbl += " (active)"
			selected = i
		}
		det := val.Description
		if val.Group != "" {
			if det != "" {
				det = "[" + val.Group + "] " + det
			} else {
				det = val.Group
			}
		}
		items = append(items, item{
			Label:  lbl,
			Detail: det,
			Action: func() {
				a.applyACPConfigOption(opt.ID, name, val.Value, val.Name)
			},
		})
	}
	a.setModal(&modal{
		Title:      name,
		Subtitle:   opt.Description,
		Compact:    true,
		AutoHeight: true,
		Items:      items,
		Selected:   selected,
		Hint:       "Enter applies setting · Esc closes",
	})
}

func (a *App) authenticateACPAgent() {
	if a.acp == nil || a.acp.client == nil {
		a.notify("Start an ACP agent session first")
		return
	}
	methods := a.acp.client.InitResult().AuthMethods
	if len(methods) == 0 {
		a.notify("Agent does not advertise authentication methods")
		return
	}
	st := a.acp
	items := make([]item, 0, len(methods))
	for _, m := range methods {
		m := m
		items = append(items, item{
			Label:  m.Name,
			Detail: m.Description,
			Action: func() {
				cl, seq := st.client, st.connectSeq
				a.notify("Authenticating via " + m.Name + "…")
				go func() {
					ctx, cancel := context.WithTimeout(a.ctx, 30*time.Second)
					defer cancel()
					err := cl.Authenticate(ctx, m.ID)
					a.post(func() {
						a.withACPSession(st, func() {
							if a.acp == nil || a.acp.connectSeq != seq {
								return
							}
							if err != nil {
								a.notify("Authentication failed: " + err.Error())
								return
							}
							a.notify("Authenticated · starting session")
							a.newACPSession()
						})
					})
				}()
			},
		})
	}
	a.setModal(&modal{
		Title:      "Authenticate " + st.agentName,
		Compact:    true,
		AutoHeight: true,
		Items:      items,
		Hint:       "Enter selects authentication method · Esc closes",
	})
}

func (a *App) resetACPApprovals() {
	if a.acp == nil || a.acp.approvals == nil {
		return
	}
	n := a.acp.approvals.Count()
	a.acp.approvals.Reset()
	a.notify(fmt.Sprintf("Cleared %d session-scoped ACP approval rule(s)", n))
}

func (a *App) showACPStderr() {
	if a.acp == nil {
		a.notify("No ACP session logs")
		return
	}
	logText := a.acp.stderrTail
	if a.acp.client != nil {
		if live := a.acp.client.RecentStderr(); live != "" {
			logText = live
		}
	}
	if strings.TrimSpace(logText) == "" {
		a.notify("ACP agent stderr log is empty")
		return
	}
	lines := strings.Split(strings.TrimRight(logText, "\n"), "\n")
	a.setModal(&modal{
		Title: "ACP Agent Logs · " + a.acp.agentName,
		Body:  lines,
		Hint:  "↑/↓ scroll · Esc closes",
	})
}

// --- acpHostBridge implements acp.HostHandler ---

type acpHostBridge struct {
	app       *App
	targetACP *acpState
	laneID    int
	laneTitle string
	seq       uint64
	root      string
	agentName string
	agentCfg  config.AgentConfig
}

func (b *acpHostBridge) acpState() *acpState {
	if b.targetACP != nil {
		return b.targetACP
	}
	return b.app.acp
}

func (b *acpHostBridge) pathGuard() acp.PathGuard {
	ws := b.app.workspace()
	return acp.PathGuard{
		Root:     b.root,
		IsRemote: ws.Target().IsRemote,
		EvalSymlinks: func(ctx context.Context, p string) (string, error) {
			return ws.EvalSymlinks(ctx, p)
		},
	}
}

func (b *acpHostBridge) OnSessionUpdate(sessionID string, update acp.ParsedUpdate) {
	st := b.targetACP
	b.app.post(func() {
		b.app.withACPSession(st, func() {
			if b.app.acp == nil || b.app.acp.connectSeq != b.seq {
				return
			}
			b.app.applyACPSessionUpdate(sessionID, update)
			b.app.touchADELaneActivity(b.app.acp, false)
		})
	})
}

func (b *acpHostBridge) recordApprovedExec(req acp.RequestPermissionParams, res acp.RequestPermissionResult) {
	st := b.acpState()
	if st == nil || res.Outcome.Outcome != acp.OutcomeSelected {
		return
	}
	if req.ToolCall.Kind != "execute" {
		return
	}
	allowed := false
	for _, opt := range req.Options {
		if opt.OptionID == res.Outcome.OptionID {
			if opt.Kind == acp.PermissionAllowOnce || opt.Kind == acp.PermissionAllowAlways {
				allowed = true
			}
			break
		}
	}
	if !allowed {
		return
	}
	keys := extractExecApprovalKeys(req.ToolCall)
	if len(keys) == 0 {
		return
	}
	exp := time.Now().Add(15 * time.Second)
	st.execPermMu.Lock()
	if st.execApproved == nil {
		st.execApproved = make(map[string]time.Time)
	}
	for _, k := range keys {
		st.execApproved[k] = exp
	}
	st.execPermMu.Unlock()
}

func (b *acpHostBridge) consumeApprovedExec(cmd, summary string) bool {
	st := b.acpState()
	if st == nil {
		return false
	}
	now := time.Now()
	st.execPermMu.Lock()
	defer st.execPermMu.Unlock()
	for k, exp := range st.execApproved {
		if now.After(exp) {
			delete(st.execApproved, k)
		}
	}
	sumKey := strings.TrimSpace(summary)
	cmdKey := strings.TrimSpace(cmd)
	matched := false
	for _, key := range []string{sumKey, cmdKey} {
		if key == "" {
			continue
		}
		if exp, ok := st.execApproved[key]; ok && now.Before(exp) {
			matched = true
			break
		}
	}
	if !matched {
		return false
	}
	// Consume both full summary and command-prefix aliases so a single-use grant
	// cannot be reused a second time.
	delete(st.execApproved, sumKey)
	delete(st.execApproved, cmdKey)
	if fields := strings.Fields(sumKey); len(fields) > 0 {
		delete(st.execApproved, fields[0])
	}
	return true
}

func extractExecApprovalKeys(tc acp.ToolCallSummary) []string {
	var keys []string
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		keys = append(keys, s)
		if fields := strings.Fields(s); len(fields) > 0 && fields[0] != s {
			keys = append(keys, fields[0])
		}
	}
	if len(tc.RawInput) > 0 {
		var obj map[string]any
		if json.Unmarshal(tc.RawInput, &obj) == nil {
			if cmd, ok := obj["command"].(string); ok {
				add(cmd)
			}
			if cmd, ok := obj["cmd"].(string); ok {
				add(cmd)
			}
		}
	}
	if title := strings.TrimSpace(tc.Title); title != "" {
		if _, after, ok := strings.Cut(title, ":"); ok {
			add(after)
		} else {
			add(title)
		}
	}
	return keys
}

func (b *acpHostBridge) RequestPermission(ctx context.Context, req acp.RequestPermissionParams) (acp.RequestPermissionResult, error) {
	st := b.acpState()
	if st == nil {
		return acp.CancelledPermissionResult(), nil
	}
	if optID, kind, ok := st.approvals.Check(b.root, req); ok {
		res := acp.SelectedPermissionResult(optID)
		b.recordApprovedExec(req, res)
		b.app.post(func() {
			b.app.withACPSession(st, func() {
				if b.app.acp != nil && b.app.acp.connectSeq == b.seq {
					b.app.appendACPSystemBlock(fmt.Sprintf("Auto-applied (%s): %s", kind, req.ToolCall.Title))
					b.app.invalidate()
				}
			})
		})
		return res, nil
	}

	pending := st.permQueue.Enqueue(b.agentName, req)
	b.app.post(func() {
		b.app.withACPSession(st, func() {
			if b.app.acp == nil || b.app.acp.connectSeq != b.seq {
				pending.Respond(acp.CancelledPermissionResult())
				return
			}
			b.app.acp.state = acp.StateWaitingPermission
			b.app.acp.permSelected = 0
			b.app.acp.permBodyTop = 0
			// Surface overlay when a new permission request enters the queue.
			b.app.acp.permMinimized = false
			b.app.recordADEPermissionEnqueued(st, pending.ID)
			b.app.touchADELaneActivity(st, true)
			b.app.invalidate()
			b.app.syncDaemonState(false)
		})
	})

	timeout := time.Duration(b.agentCfg.EffectivePermissionTimeoutSec()) * time.Second
	if timeout <= 0 {
		timeout = acpDefaultPermTimeout
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()

	postCleanup := func() {
		b.app.post(func() {
			b.app.withACPSession(st, func() {
				b.app.removeADEPermissionOrder(st, pending.ID)
				if b.app.acp != nil && b.app.acp.connectSeq == b.seq {
					if b.app.acp.permQueue.Len() == 0 {
						if b.app.acp.turnActive {
							b.app.acp.state = acp.StatePrompting
						} else if b.app.acp.state == acp.StateWaitingPermission {
							b.app.acp.state = acp.StateReady
						}
					}
					b.app.invalidate()
					b.app.syncDaemonState(false)
				}
			})
		})
	}

	select {
	case res := <-pending.ResultChan():
		b.recordApprovedExec(req, res)
		postCleanup()
		return res, nil
	case <-ctx.Done():
		st.permQueue.Remove(pending.ID)
		pending.Respond(acp.CancelledPermissionResult())
		postCleanup()
		return acp.CancelledPermissionResult(), nil
	case <-timer.C:
		st.permQueue.Remove(pending.ID)
		pending.Respond(acp.CancelledPermissionResult())
		postCleanup()
		return acp.CancelledPermissionResult(), nil
	}
}

func relPathForGuard(root, resolved string, isRemote bool) string {
	if isRemote {
		trimmed := strings.TrimPrefix(resolved, strings.TrimSuffix(root, "/")+"/")
		return strings.TrimPrefix(trimmed, "/")
	}
	if rel, err := filepath.Rel(root, resolved); err == nil && rel != "" && !strings.HasPrefix(rel, "..") {
		return filepath.ToSlash(rel)
	}
	return filepath.Base(resolved)
}

func (b *acpHostBridge) ReadTextFile(ctx context.Context, req acp.ReadTextFileParams) (string, error) {
	resolved, err := b.pathGuard().ResolveRead(ctx, b.root, req.Path)
	if err != nil {
		return "", err
	}
	ws := b.app.workspace()
	rel := relPathForGuard(b.root, resolved, ws.Target().IsRemote)
	if acp.IsSensitiveReadPath(rel) {
		switch b.agentCfg.EffectiveSensitiveFilePolicy() {
		case "block":
			return "", fmt.Errorf("%w: reading sensitive file %s is blocked", acp.ErrProtectedPath, rel)
		case "confirm":
			rawIn, _ := json.Marshal(map[string]any{"path": rel})
			permRes, perr := b.RequestPermission(ctx, acp.RequestPermissionParams{
				SessionID: req.SessionID,
				ToolCall: acp.ToolCallSummary{
					ToolCallID: "sensitive-read-" + shortID(rel),
					Title:      "Read sensitive file: " + rel,
					Kind:       "read",
					Locations:  []acp.ToolCallLocation{{Path: resolved}},
					RawInput:   rawIn,
				},
				Options: []acp.PermissionOption{
					{OptionID: "allow_once", Name: "Allow once", Kind: acp.PermissionAllowOnce},
					{OptionID: "allow_always", Name: "Allow always (this file)", Kind: acp.PermissionAllowAlways},
					{OptionID: "reject_once", Name: "Reject", Kind: acp.PermissionRejectOnce},
				},
			})
			if perr != nil {
				return "", perr
			}
			if permRes.Outcome.Outcome != acp.OutcomeSelected || permRes.Outcome.OptionID == "reject_once" {
				return "", fmt.Errorf("%w: sensitive file read rejected by user", acp.ErrProtectedPath)
			}
		}
	}

	// Prefer live in-memory buffer when the document is open in SunBook (includes unsaved edits).
	type memSnap struct {
		found   bool
		content string
	}
	snapCh := make(chan memSnap, 1)
	b.app.post(func() {
		for _, d := range b.app.docs {
			if d != nil && d.Buffer != nil && sameCanonicalPath(d.Path, resolved) {
				snapCh <- memSnap{found: true, content: d.Buffer.String()}
				return
			}
		}
		snapCh <- memSnap{}
	})
	select {
	case snap := <-snapCh:
		if snap.found {
			if len(snap.content) > acp.MaxReadFileBytes {
				return "", acp.ErrFileTooLarge
			}
			return acp.SliceLines(snap.content, req.Line, req.Limit), nil
		}
	case <-ctx.Done():
		return "", ctx.Err()
	case <-time.After(2 * time.Second):
	}

	// Check file size via Stat before loading the full file into memory.
	if info, serr := ws.Stat(ctx, resolved); serr == nil {
		if info.Size > int64(acp.MaxReadFileBytes) {
			return "", acp.ErrFileTooLarge
		}
	}
	_, data, exists, _, err := ws.FileStore().OpenData(resolved)
	if err != nil {
		return "", err
	}
	if !exists {
		return "", os.ErrNotExist
	}
	if len(data) > acp.MaxReadFileBytes {
		return "", acp.ErrFileTooLarge
	}
	if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
		return "", acp.ErrInvalidTextContent
	}
	textStr := strings.ReplaceAll(string(data), "\r\n", "\n")
	return acp.SliceLines(textStr, req.Line, req.Limit), nil
}

func (b *acpHostBridge) WriteTextFile(ctx context.Context, req acp.WriteTextFileParams) error {
	if err := acp.ValidateTextPayload(req.Content, acp.MaxWriteFileBytes); err != nil {
		return err
	}
	resolved, err := b.pathGuard().ResolveWrite(ctx, b.root, req.Path)
	if err != nil {
		return err
	}

	ws := b.app.workspace()
	parentDir := filepath.Dir(resolved)
	if ws.Target().IsRemote {
		parentDir = stdpath.Dir(resolved)
	}
	if parentDir != "" && parentDir != "." && parentDir != "/" {
		if err := ws.MkdirAll(ctx, parentDir, 0755); err != nil {
			return err
		}
	}

	// Capture pre-edit baseline off the UI thread and abort if the baseline read fails
	// so we never write blindly without an accurate concurrency check.
	var (
		diskBase      string
		diskExists    bool
		diskBaseValid = true
		diskState     editor.DiskState
	)
	_, data, exists, st, err := ws.FileStore().OpenData(resolved)
	if err != nil {
		return err
	}
	if exists {
		diskExists = true
		diskState = st
		if bytes.IndexByte(data, 0) < 0 && utf8.Valid(data) {
			diskBase, _, _ = editor.DecodeText(data)
		} else {
			diskBaseValid = false
		}
	}

	// Register self-write fingerprint BEFORE persisting so fsnotify won't double-count.
	// Use the goroutine-safe fingerprint path only; UI review sequence & state update
	// happen inside the UI-loop post callback below.
	normalized := strings.ReplaceAll(req.Content, "\r\n", "\n")
	writtenBytes := []byte(normalized)
	b.app.recordSelfWriteFingerprint(resolved, writtenBytes)

	// Use conditional save (force=false) against the captured hash & existence state
	// so concurrent disk modifications are preserved and surfaced as editor.ErrConflict.
	savedState, err := ws.FileStore().SaveData(resolved, writtenBytes, diskState.Hash, diskExists, false)
	if err != nil {
		return err
	}
	decodedText, savedBOM, savedCRLF := editor.DecodeText(writtenBytes)

	doneCh := make(chan struct{}, 1)
	targetACP := b.targetACP
	b.app.post(func() {
		defer func() { doneCh <- struct{}{} }()
		b.app.withACPSession(targetACP, func() {
			conflictNotice := b.app.checkSharedLaneWriteConflict(resolved, b.laneID, b.laneTitle)
			b.app.onACPFileWrittenWithState(resolved, diskBase, diskExists, diskBaseValid, decodedText, savedBOM, savedCRLF, b.agentName, savedState)
			if conflictNotice != "" {
				_, revSt, _ := b.app.reviewTargetForCurrentACP()
				if revSt != nil && revSt.Session != nil {
					if rf := revSt.Session.FileByPath(b.app.canonicalReviewPath(resolved)); rf != nil {
						rf.ExternalConflict = true
					}
					if b.app.reviewingAgent() {
						b.app.rebuildReviewRows()
					}
				}
				b.app.appendACPSystemBlockKind("error", conflictNotice)
				b.app.notify(conflictNotice)
			}
		})
	})
	select {
	case <-doneCh:
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
	}
	return nil
}

func (b *acpHostBridge) CreateTerminal(ctx context.Context, req acp.TerminalCreateParams) (string, error) {
	if strings.TrimSpace(req.Command) == "" {
		return "", errors.New("terminal command is required")
	}
	cwd, err := b.pathGuard().ResolveDir(ctx, req.CWD)
	if err != nil {
		return "", err
	}
	// If agent did not ask for permission first and config demands it, enforce local approval.
	cmdSummary := strings.TrimSpace(req.Command + " " + strings.Join(req.Args, " "))
	if b.agentCfg.RequiresTerminalPermission() && !b.consumeApprovedExec(req.Command, cmdSummary) {
		rawIn, _ := json.Marshal(map[string]any{"command": cmdSummary, "cwd": cwd})
		permRes, err := b.RequestPermission(ctx, acp.RequestPermissionParams{
			SessionID: req.SessionID,
			ToolCall: acp.ToolCallSummary{
				ToolCallID: "term-create-" + shortID(cmdSummary),
				Title:      "Run command: " + cmdSummary,
				Kind:       "execute",
				RawInput:   rawIn,
			},
			Options: []acp.PermissionOption{
				{OptionID: "allow_once", Name: "Allow once", Kind: acp.PermissionAllowOnce},
				{OptionID: "allow_always", Name: "Allow always (this command)", Kind: acp.PermissionAllowAlways},
				{OptionID: "reject_once", Name: "Reject", Kind: acp.PermissionRejectOnce},
			},
		})
		if err != nil {
			return "", err
		}
		if permRes.Outcome.Outcome != acp.OutcomeSelected || permRes.Outcome.OptionID == "reject_once" {
			return "", errors.New("terminal execution rejected by user")
		}
	}

	ws := b.app.workspace()
	st := b.acpState()
	if st == nil {
		return "", errors.New("acp session closed")
	}
	id := fmt.Sprintf("acp-term-%d", st.termSeq.Add(1))
	limit := acpDefaultTermOutLimit
	if req.OutputByteLimit != nil && *req.OutputByteLimit > 0 {
		limit = min(*req.OutputByteLimit, 2<<20)
	}
	mt := &acpManagedTerminal{
		id:        id,
		sessionID: req.SessionID,
		limit:     limit,
		exitDone:  make(chan struct{}),
	}
	var envList []string
	for _, e := range req.Env {
		if e.Name != "" && !strings.ContainsAny(e.Name, "=\x00") && !strings.ContainsRune(e.Value, 0) {
			envList = append(envList, e.Name+"="+e.Value)
		}
	}
	sess, err := ws.StartTerminalWithOptions(ctx, terminal.StartOptions{
		Shell:  req.Command,
		Args:   append([]string(nil), req.Args...),
		Env:    envList,
		Dir:    cwd,
		Width:  120,
		Height: 30,
		OnOutput: func(p []byte) {
			mt.appendOutput(p)
		},
		OnExited: func(info terminal.ExitInfo) {
			mt.markExited(info.Code)
		},
	})
	if err != nil {
		return "", err
	}
	mt.sess = sess
	st.termMu.Lock()
	if st.terms == nil {
		st.terms = make(map[string]*acpManagedTerminal)
	}
	st.terms[id] = mt
	st.termMu.Unlock()
	return id, nil
}

func (b *acpHostBridge) lookupTerminal(terminalID string) (*acpManagedTerminal, error) {
	st := b.acpState()
	if st == nil {
		return nil, errors.New("acp session closed")
	}
	st.termMu.Lock()
	mt := st.terms[terminalID]
	st.termMu.Unlock()
	if mt == nil {
		return nil, fmt.Errorf("unknown terminalId %q", terminalID)
	}
	return mt, nil
}

func (b *acpHostBridge) TerminalOutput(_ context.Context, _, terminalID string) (acp.TerminalOutputResult, error) {
	mt, err := b.lookupTerminal(terminalID)
	if err != nil {
		return acp.TerminalOutputResult{}, err
	}
	return mt.snapshot(), nil
}

func (b *acpHostBridge) TerminalWaitForExit(ctx context.Context, _, terminalID string) (acp.TerminalWaitForExitResult, error) {
	mt, err := b.lookupTerminal(terminalID)
	if err != nil {
		return acp.TerminalWaitForExitResult{}, err
	}
	select {
	case <-mt.exitDone:
		mt.mu.Lock()
		code := mt.exitCode
		mt.mu.Unlock()
		return acp.TerminalWaitForExitResult{ExitCode: &code}, nil
	case <-ctx.Done():
		return acp.TerminalWaitForExitResult{}, ctx.Err()
	}
}

func (b *acpHostBridge) TerminalKill(_ context.Context, _, terminalID string) error {
	mt, err := b.lookupTerminal(terminalID)
	if err != nil {
		return err
	}
	mt.kill()
	return nil
}

func (b *acpHostBridge) TerminalRelease(_ context.Context, _, terminalID string) error {
	st := b.acpState()
	if st == nil {
		return nil
	}
	st.termMu.Lock()
	mt := st.terms[terminalID]
	delete(st.terms, terminalID)
	st.termMu.Unlock()
	if mt != nil {
		mt.kill()
	}
	return nil
}

func (b *acpHostBridge) OnProcessExit(err error, stderrTail string) {
	st := b.targetACP
	b.app.post(func() {
		b.app.withACPSession(st, func() {
			if b.app.acp == nil || b.app.acp.connectSeq != b.seq {
				return
			}
			cur := b.app.acp
			cur.stderrTail = stderrTail
			if cur.cancelTimer != nil {
				cur.cancelTimer.Stop()
				cur.cancelTimer = nil
			}
			cur.turnActive = false
			if cur.turnCancel != nil {
				cur.turnCancel()
				cur.turnCancel = nil
			}
			cur.permQueue.CancelAll()
			if b.laneID > 0 {
				b.app.removeAllADEPermissionsForLane(b.laneID)
			}
			b.app.releaseAllACPTerminals()
			cur.client = nil
			cur.state = acp.StateError
			msg := b.agentName + " process exited"
			if err != nil {
				msg = fmt.Sprintf("%s exited: %v", b.agentName, err)
			}
			cur.lastError = msg
			b.app.appendACPSystemBlock(msg + " · run ACP: Restart Agent or reconnect")
			b.app.touchADELaneActivity(cur, true)
			b.app.invalidate()
			b.app.syncDaemonState(false)
		})
	})
}

// --- SessionUpdate ingestion into transcript blocks ---

func (a *App) applyACPSessionUpdate(sessionID string, u acp.ParsedUpdate) {
	st := a.ensureACP()
	if st.viewingSnapshot {
		return
	}
	if st.sessionLoading {
		if sessionID != "" && st.loadingSessionID != "" && sessionID != st.loadingSessionID {
			return
		}
	} else if st.sessionID != "" && sessionID != "" && sessionID != st.sessionID {
		return
	}
	switch u.Kind {
	case acp.UpdateUserMessageChunk:
		if u.Content != nil && u.Content.Text != "" {
			blk := a.ensureStreamingACPBlock(acpBlockUser, u.MessageID)
			a.appendToACPBlock(blk, u.Content.Text)
			a.scheduleACPRender()
		}
	case acp.UpdateAgentMessageChunk:
		if u.Content != nil && u.Content.Text != "" {
			a.finalizeStreamingThoughts()
			blk := a.ensureStreamingACPBlock(acpBlockAssistant, u.MessageID)
			blk.Streaming = true
			if !blk.HasPriorProcess && a.turnHasPriorProcess(blk) {
				blk.HasPriorProcess = true
			}
			if blk.Model == "" {
				blk.Model = st.agentName
			}
			a.appendToACPBlock(blk, u.Content.Text)
			a.scheduleACPRender()
		}
	case acp.UpdateAgentThoughtChunk:
		if u.Content != nil && u.Content.Text != "" {
			blk := a.ensureStreamingACPBlock(acpBlockThought, u.MessageID)
			if blk.StartedAt.IsZero() {
				blk.StartedAt = time.Now()
			}
			blk.Streaming = true
			a.appendToACPBlock(blk, u.Content.Text)
			a.scheduleACPRender()
		}
	case acp.UpdatePlan:
		var blk *acpTranscriptBlock
		for i := len(st.blocks) - 1; i >= 0; i-- {
			if st.blocks[i].Kind == acpBlockPlan {
				blk = st.blocks[i]
				break
			}
			if st.blocks[i].Kind == acpBlockUser {
				break
			}
		}
		if blk == nil {
			blk = a.newACPBlock(acpBlockPlan)
			blk.Title = "Plan"
		}
		blk.Plan = append([]acp.PlanEntry(nil), u.Plan...)
		blk.Rev++
		a.invalidate()
	case acp.UpdateToolCall, acp.UpdateToolCallUpdate:
		if u.ToolCall != nil {
			a.finalizeStreamingThoughts()
			a.markTurnAssistantsIntermediate()
			a.applyACPToolCallUpdate(u.ToolCall)
			a.invalidate()
		}
	case acp.UpdateAvailableCommandsUpdate:
		st.availableCommands = append([]acp.AvailableCommand(nil), u.AvailableCommands...)
	case acp.UpdateCurrentModeUpdate:
		if st.modes == nil {
			st.modes = &acp.SessionModeState{}
		}
		st.modes.CurrentModeID = u.CurrentModeID
		a.invalidate()
	case acp.UpdateConfigOptionUpdate:
		st.configOptions = append([]acp.SessionConfigOption(nil), u.ConfigOptions...)
		a.invalidate()
	default:
		if u.Kind != "" {
			blk := a.newACPBlock(acpBlockToolCall)
			blk.Title = "Event: " + u.Kind
			blk.ToolKind = "other"
			blk.Status = "completed"
			blk.Collapsed = true
			if len(u.Raw) > 0 {
				raw := string(u.Raw)
				if len(raw) > 512 {
					raw = raw[:512] + "…"
				}
				a.appendToACPBlock(blk, raw)
			}
			a.invalidate()
		}
	}
}

func (a *App) applyACPToolCallUpdate(tc *acp.ToolCallUpdatePayload) {
	st := a.ensureACP()
	var blk *acpTranscriptBlock
	for i := len(st.blocks) - 1; i >= 0; i-- {
		if st.blocks[i].Kind == acpBlockToolCall && st.blocks[i].ToolCallID == tc.ToolCallID {
			blk = st.blocks[i]
			break
		}
	}
	if blk == nil {
		blk = a.newACPBlock(acpBlockToolCall)
		blk.ToolCallID = tc.ToolCallID
		blk.Status = "pending"
		blk.StartedAt = time.Now()
		blk.Collapsed = true
	}
	if tc.Title != nil && *tc.Title != "" {
		blk.Title = *tc.Title
	}
	if tc.Kind != nil && *tc.Kind != "" {
		blk.ToolKind = *tc.Kind
	}
	if tc.Status != nil && *tc.Status != "" {
		blk.Status = *tc.Status
		if *tc.Status == "completed" || *tc.Status == "failed" {
			if blk.FinishedAt.IsZero() {
				blk.FinishedAt = time.Now()
			}
			if *tc.Status == "failed" {
				blk.IsError = true
			}
		}
	}
	if len(tc.RawInput) > 0 && len(blk.RawInput) == 0 {
		blk.RawInput = append(json.RawMessage(nil), tc.RawInput...)
		blk.ArgSummary = summarizeToolArgs(blk.ToolName, blk.RawInput)
	}
	if len(tc.Locations) > 0 {
		blk.Locations = append([]acp.ToolCallLocation(nil), tc.Locations...)
		for _, loc := range tc.Locations {
			if loc.Path != "" {
				a.addReviewWatchHint(loc.Path)
			}
		}
	}
	for _, item := range tc.Content {
		switch item.Type {
		case "content":
			if item.Content != nil && item.Content.Text != "" {
				a.appendToACPBlock(blk, item.Content.Text+"\n")
			}
		case "diff":
			if item.Path != "" {
				oldText := ""
				oldExists := false
				if item.OldText != nil {
					oldText = *item.OldText
					oldExists = true
				}
				diffRes := review.ComputeDiff(oldText, item.NewText, 1)
				blk.DiffAdded += diffRes.Added
				blk.DiffRem += diffRes.Removed
				if !containsString(blk.DiffPaths, item.Path) {
					blk.DiffPaths = append(blk.DiffPaths, item.Path)
				}
				a.onACPToolDiff(item.Path, oldText, oldExists, item.NewText, st.agentName)
			}
		case "terminal":
			if item.TerminalID != "" {
				blk.TermID = item.TerminalID
				st.termMu.Lock()
				mt := st.terms[item.TerminalID]
				st.termMu.Unlock()
				if mt != nil {
					snap := mt.snapshot()
					blk.TermTail = tailLines(snap.Output, 8)
				}
			}
		}
	}
	blk.Rev++
}

func (a *App) newACPBlock(kind acpBlockKind) *acpTranscriptBlock {
	st := a.ensureACP()
	st.blockSeq++
	collapsed := false
	if kind == acpBlockThought {
		collapsed = a.cfg.NativeAgent.UI.EffectiveThinkingDisplay() == config.ThinkingDisplayCollapsed
	}
	blk := &acpTranscriptBlock{
		ID:          fmt.Sprintf("b-%d", st.blockSeq),
		Kind:        kind,
		CreatedAt:   time.Now(),
		Collapsed:   collapsed,
		cachedWidth: -1,
		Rev:         1,
	}
	st.blocks = append(st.blocks, blk)
	return blk
}

// finalizeStreamingThoughts marks any currently streaming thought block complete
// and auto-collapses it when thinkingDisplay is "stream_collapse" (unless manually toggled).
func (a *App) finalizeStreamingThoughts() {
	if a.acp == nil {
		return
	}
	autoCollapse := a.cfg.NativeAgent.UI.EffectiveThinkingDisplay() == config.ThinkingDisplayStreamCollapse
	now := time.Now()
	for i := len(a.acp.blocks) - 1; i >= 0; i-- {
		blk := a.acp.blocks[i]
		if blk.Kind == acpBlockThought && blk.Streaming {
			blk.Streaming = false
			if blk.FinishedAt.IsZero() {
				blk.FinishedAt = now
			}
			if autoCollapse && !blk.UserToggled {
				blk.Collapsed = true
			}
			blk.Rev++
		}
	}
}

func (a *App) finalizeStreamingAssistants() {
	if a.acp == nil {
		return
	}
	now := time.Now()
	for i := len(a.acp.blocks) - 1; i >= 0; i-- {
		blk := a.acp.blocks[i]
		if blk.Kind == acpBlockAssistant && blk.Streaming {
			blk.Streaming = false
			if blk.FinishedAt.IsZero() {
				blk.FinishedAt = now
			}
			blk.Rev++
		}
	}
}

// markTurnAssistantsIntermediate marks any assistant text blocks emitted earlier
// in the current turn (before tool calls or subagents) as intermediate narration
// so they render softly on the process rail rather than competing with the final result.
func (a *App) markTurnAssistantsIntermediate() {
	if a.acp == nil {
		return
	}
	for i := len(a.acp.blocks) - 1; i >= 0; i-- {
		blk := a.acp.blocks[i]
		if blk.Kind == acpBlockUser {
			break
		}
		if blk.Kind == acpBlockAssistant {
			changed := false
			if !blk.Intermediate {
				blk.Intermediate = true
				changed = true
			}
			if blk.Streaming {
				blk.Streaming = false
				changed = true
			}
			if changed {
				blk.Rev++
			}
		}
	}
}

// turnHasPriorProcess reports whether the current turn already contains reasoning,
// tool calls, plan updates, or intermediate assistant narration before exclude.
func (a *App) turnHasPriorProcess(exclude *acpTranscriptBlock) bool {
	if a.acp == nil {
		return false
	}
	for i := len(a.acp.blocks) - 1; i >= 0; i-- {
		blk := a.acp.blocks[i]
		if blk == exclude {
			continue
		}
		if blk.Kind == acpBlockUser {
			break
		}
		switch blk.Kind {
		case acpBlockThought, acpBlockToolCall, acpBlockPlan:
			return true
		case acpBlockAssistant:
			if blk.Intermediate {
				return true
			}
		}
	}
	return false
}

func (a *App) pushACPInputHistory(prompt string) {
	st := a.ensureACP()
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return
	}
	if n := len(st.inputHistory); n > 0 && st.inputHistory[n-1] == prompt {
		st.historyIdx = -1
		st.historyDraft = ""
		return
	}
	st.inputHistory = append(st.inputHistory, prompt)
	if len(st.inputHistory) > acpMaxInputHistory {
		st.inputHistory = st.inputHistory[len(st.inputHistory)-acpMaxInputHistory:]
	}
	st.historyIdx = -1
	st.historyDraft = ""
}

func (a *App) toggleACPMaximize() {
	st := a.ensureACP()
	if !st.open {
		a.openACPPanel()
		if !st.open {
			return
		}
	}
	st.maximized = !st.maximized
	a.invalidate()
}

func (a *App) toggleAllACPThoughts() {
	if a.acp == nil {
		return
	}
	anyExpanded := false
	count := 0
	for _, blk := range a.acp.blocks {
		if blk.Kind == acpBlockThought {
			count++
			if !blk.Collapsed {
				anyExpanded = true
			}
		}
	}
	if count == 0 {
		a.notify("No thinking blocks in current conversation")
		return
	}
	nextCollapsed := anyExpanded
	for _, blk := range a.acp.blocks {
		if blk.Kind == acpBlockThought {
			blk.Collapsed = nextCollapsed
			blk.UserToggled = true
			blk.Rev++
		}
	}
	if nextCollapsed {
		a.notify(fmt.Sprintf("Collapsed %d thinking block(s)", count))
	} else {
		a.notify(fmt.Sprintf("Expanded %d thinking block(s)", count))
	}
	a.invalidate()
}

func (a *App) copySelectedACPBlock() {
	if a.acp == nil || len(a.acp.blocks) == 0 {
		a.notify("Agent transcript is empty")
		return
	}
	st := a.acp
	var target *acpTranscriptBlock
	if st.selectedBlock >= 0 && st.selectedBlock < len(st.blocks) {
		target = st.blocks[st.selectedBlock]
	}
	if target == nil {
		for i := len(st.blocks) - 1; i >= 0; i-- {
			if st.blocks[i].Kind == acpBlockAssistant && strings.TrimSpace(st.blocks[i].Text.String()) != "" {
				target = st.blocks[i]
				break
			}
		}
	}
	if target == nil {
		target = st.blocks[len(st.blocks)-1]
	}
	content := strings.TrimSpace(target.Text.String())
	if content == "" && target.TermTail != "" {
		content = target.TermTail
	}
	if content == "" && target.Title != "" {
		content = target.Title
	}
	if content == "" {
		a.notify("Selected block has no text to copy")
		return
	}
	a.writeClipboard(content, false)
	a.notify("Copied agent block to clipboard")
}

func (a *App) inspectACPToolBlock(blk *acpTranscriptBlock) {
	if blk == nil {
		return
	}
	var sb strings.Builder
	title := blk.Title
	if title == "" {
		title = blk.ToolName
	}
	if title == "" {
		title = "Tool Output"
	}
	fmt.Fprintf(&sb, "Tool:     %s\n", title)
	if blk.ToolName != "" && blk.ToolName != title {
		fmt.Fprintf(&sb, "Name:     %s\n", blk.ToolName)
	}
	if blk.MCPServer != "" {
		fmt.Fprintf(&sb, "MCP:      %s\n", blk.MCPServer)
	}
	if blk.SubagentRole != "" {
		fmt.Fprintf(&sb, "Subagent: %s\n", blk.SubagentRole)
	}
	fmt.Fprintf(&sb, "Status:   %s\n", blk.Status)
	if dur := formatBlockDuration(blk); dur != "" {
		fmt.Fprintf(&sb, "Duration: %s\n", dur)
	}
	if len(blk.Locations) > 0 {
		sb.WriteString("\nLocations:\n")
		for _, loc := range blk.Locations {
			if loc.Line != nil && *loc.Line > 0 {
				fmt.Fprintf(&sb, "  - %s:%d\n", a.workspaceRelPath(loc.Path), *loc.Line)
			} else {
				fmt.Fprintf(&sb, "  - %s\n", a.workspaceRelPath(loc.Path))
			}
		}
	}
	if len(blk.RawInput) > 0 {
		sb.WriteString("\nArguments:\n")
		var pretty bytes.Buffer
		if json.Indent(&pretty, blk.RawInput, "  ", "  ") == nil {
			sb.WriteString("  ")
			sb.WriteString(pretty.String())
			sb.WriteByte('\n')
		} else {
			sb.WriteString("  ")
			sb.WriteString(string(blk.RawInput))
			sb.WriteByte('\n')
		}
	}
	output := blk.Text.String()
	if blk.SpillPath != "" {
		if data, err := os.ReadFile(blk.SpillPath); err == nil && len(data) > 0 {
			output = string(data)
		}
	}
	if strings.TrimSpace(blk.TermTail) != "" {
		sb.WriteString("\nTerminal Output:\n")
		sb.WriteString(blk.TermTail)
		sb.WriteByte('\n')
	}
	if strings.TrimSpace(output) != "" {
		sb.WriteString("\nOutput:\n")
		sb.WriteString(output)
		sb.WriteByte('\n')
	}
	a.showText("Tool Details · "+title, sb.String())
}

func (a *App) agentSkillsConfigDir() string {
	if a.cfg.FilePath != "" {
		return filepath.Dir(a.cfg.FilePath)
	}
	if ucd, err := os.UserConfigDir(); err == nil && ucd != "" {
		return filepath.Join(ucd, "SunBook")
	}
	return ""
}

// agentSkills returns the discovered skill catalog for the current workspace.
func (a *App) agentSkills() []skills.Skill {
	st := a.ensureACP()
	if st.nativeSession != nil {
		list := st.nativeSession.Skills(a.ctx)
		st.skillsCache = list
		st.skillsCacheLoaded = true
		return list
	}
	if !st.skillsCacheLoaded {
		a.refreshAgentSkillsCache()
	}
	return st.skillsCache
}

func (a *App) refreshAgentSkillsCache() []skills.Skill {
	st := a.ensureACP()
	if st.nativeSession != nil {
		list := st.nativeSession.ReloadSkills(a.ctx, a.cfg.NativeAgent.Skills)
		st.skillsCache = list
		st.skillsCacheLoaded = true
		return list
	}
	cat := skills.Discover(a.ctx, skills.DiscoverOptions{
		WorkspaceRoot: a.root,
		IsRemote:      a.isRemote(),
		Backend:       a.workspace(),
		ConfigDir:     a.agentSkillsConfigDir(),
		Config:        a.cfg.NativeAgent.Skills,
	})
	st.skillsCache = cat.All()
	st.skillsCacheLoaded = true
	return st.skillsCache
}

// invalidateWorkspaceMCPCache clears cached idle workspace MCP discovery so the
// next status read (or immediate background refresh) picks up workspace/trust/config changes.
func (a *App) invalidateWorkspaceMCPCache(triggerRefresh bool) {
	if a.acp == nil {
		return
	}
	st := a.acp
	st.mcpWorkspaceCache = nil
	st.mcpWorkspaceCacheRoot = ""
	st.mcpWorkspaceCacheRO = false
	st.mcpWorkspaceLoaded = false
	st.mcpWorkspaceLoading = false
	st.mcpWorkspaceSeq++
	if triggerRefresh && !a.readOnly && st.nativeSession == nil {
		a.refreshWorkspaceMCPCacheAsync()
	}
}

// onWorkspaceMCPFilesChanged responds to file watcher create/write/remove/rename
// events (and watcher overflow) affecting workspace .mcp.json or .sunbook/mcp.json.
func (a *App) onWorkspaceMCPFilesChanged() {
	if a.acp == nil {
		return
	}
	if a.readOnly {
		a.invalidateWorkspaceMCPCache(false)
		return
	}
	if a.acp.nativeSession != nil {
		a.invalidateWorkspaceMCPCache(false)
		a.reconcileActiveNativeMCPAsync()
		return
	}
	a.invalidateWorkspaceMCPCache(true)
}

// refreshWorkspaceMCPCacheAsync reads workspace .mcp.json / .sunbook/mcp.json off the UI
// goroutine and caches both empty and populated results so redraws never block on disk/SSH RPCs.
func (a *App) refreshWorkspaceMCPCacheAsync() {
	st := a.ensureACP()
	if a.readOnly || strings.TrimSpace(a.root) == "" {
		st.mcpWorkspaceCache = nil
		st.mcpWorkspaceCacheRoot = a.root
		st.mcpWorkspaceCacheRO = a.readOnly
		st.mcpWorkspaceLoaded = true
		st.mcpWorkspaceLoading = false
		return
	}
	if st.mcpWorkspaceLoading && st.mcpWorkspaceCacheRoot == a.root && st.mcpWorkspaceCacheRO == a.readOnly {
		return
	}
	st.mcpWorkspaceSeq++
	seq := st.mcpWorkspaceSeq
	root := a.root
	isRemote := a.isRemote()
	backend := a.workspace()
	st.mcpWorkspaceCacheRoot = root
	st.mcpWorkspaceCacheRO = false
	st.mcpWorkspaceLoading = true
	ctx := a.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		wsMCP := tools.DiscoverWorkspaceMCP(ctx, backend, root, isRemote)
		a.post(func() {
			a.withACPSession(st, func() {
				if a.acp == nil || a.acp.mcpWorkspaceSeq != seq {
					return
				}
				if a.root != root || a.readOnly {
					a.acp.mcpWorkspaceLoading = false
					return
				}
				a.acp.mcpWorkspaceCache = wsMCP
				a.acp.mcpWorkspaceCacheRoot = root
				a.acp.mcpWorkspaceCacheRO = false
				a.acp.mcpWorkspaceLoaded = true
				a.acp.mcpWorkspaceLoading = false
				if modalKindOf(a.modal) == modalKindAgentConfig {
					if cm := a.modal.agentConfig(); cm != nil && cm.ActiveTab == agentTabMCP {
						selKey := ""
						if a.modal.Selected >= 0 && a.modal.Selected < len(a.modal.Visible) {
							selKey = a.modal.Visible[a.modal.Selected].Path
						}
						a.openAgentConfigModal(agentTabMCP, selKey)
						return
					}
				}
				a.invalidate()
			})
		})
	}()
}

// agentMCPStatuses returns live MCP server statuses when a native session is active,
// or cached discovered statuses (global + trusted workspace) when idle.
// It never performs synchronous disk or Remote-SSH reads during UI redraws.
func (a *App) agentMCPStatuses() []tools.MCPServerStatus {
	st := a.ensureACP()
	if st.nativeSession != nil {
		live := st.nativeSession.MCPStatus()
		if len(live) > 0 || len(st.mcpStatuses) > 0 {
			st.mcpStatuses = live
		}
		if len(live) > 0 {
			return live
		}
	}
	var wsMCP []config.DiscoveredMCPServer
	if !a.readOnly {
		if !st.mcpWorkspaceLoaded || st.mcpWorkspaceCacheRoot != a.root || st.mcpWorkspaceCacheRO != a.readOnly {
			a.refreshWorkspaceMCPCacheAsync()
		}
		if st.mcpWorkspaceLoaded && st.mcpWorkspaceCacheRoot == a.root && st.mcpWorkspaceCacheRO == a.readOnly {
			wsMCP = st.mcpWorkspaceCache
		}
	}
	merged := config.MergeMCPServers(a.cfg.NativeAgent.MCPServers, wsMCP)
	out := make([]tools.MCPServerStatus, 0, len(merged))
	for _, entry := range merged {
		state := tools.MCPStateDisconnected
		if entry.Error != "" {
			state = tools.MCPStateError
		} else if entry.Config.Disabled {
			state = tools.MCPStateDisabled
		}
		_, rebindReq := config.ResolveBoundMCPSecrets(entry, a.cfg.AgentMCPSecrets)
		out = append(out, tools.MCPServerStatus{
			ID:                   entry.ID,
			Source:               entry.Source,
			BindingScope:         entry.BindingScope,
			Config:               config.CloneMCPServerConfig(entry.Config),
			State:                state,
			LastError:            entry.Error,
			SecretRebindRequired: rebindReq,
		})
	}
	return out
}

func (a *App) agentMCPCounts() (connected, total int) {
	for _, s := range a.agentMCPStatuses() {
		if s.State == tools.MCPStateDisabled {
			continue
		}
		total++
		if s.State == tools.MCPStateConnected {
			connected++
		}
	}
	return connected, total
}

func (a *App) agentEnabledSkillCount() int {
	n := 0
	for _, s := range a.agentSkills() {
		if !s.Disabled {
			n++
		}
	}
	return n
}

func (a *App) ensureStreamingACPBlock(kind acpBlockKind, messageID string) *acpTranscriptBlock {
	st := a.ensureACP()
	if n := len(st.blocks); n > 0 {
		last := st.blocks[n-1]
		if last.Kind == kind && (messageID == "" || last.MessageID == messageID) {
			return last
		}
	}
	blk := a.newACPBlock(kind)
	blk.MessageID = messageID
	return blk
}

func (a *App) appendToACPBlock(blk *acpTranscriptBlock, chunk string) {
	st := a.ensureACP()
	// Evict oldest completed blocks if transcript exceeds the 8 MiB memory budget
	// so live streaming output is never silently dropped.
	evicted := false
	for st.transcriptSize+len(chunk) > acpMaxTranscriptBytes && len(st.blocks) > 1 {
		dropIdx := 0
		if st.blocks[0] == blk {
			break
		}
		if st.blocks[0].Kind == acpBlockSystem && strings.HasPrefix(st.blocks[0].Text.String(), "Earlier transcript") && len(st.blocks) > 2 {
			dropIdx = 1
			if st.blocks[1] == blk {
				break
			}
		}
		dropped := st.blocks[dropIdx]
		st.transcriptSize = max(0, st.transcriptSize-dropped.Text.Len())
		st.blocks = append(st.blocks[:dropIdx], st.blocks[dropIdx+1:]...)
		evicted = true
	}
	if evicted {
		if len(st.blocks) == 0 || st.blocks[0].Kind != acpBlockSystem || !strings.HasPrefix(st.blocks[0].Text.String(), "Earlier transcript") {
			notice := &acpTranscriptBlock{
				ID:          fmt.Sprintf("b-evict-%d", st.blockSeq+1),
				Kind:        acpBlockSystem,
				cachedWidth: -1,
				Rev:         1,
			}
			notice.Text.WriteString("Earlier transcript trimmed to stay within 8 MiB memory cap")
			st.blocks = append([]*acpTranscriptBlock{notice}, st.blocks...)
		}
		st.selectedBlock = -1
	}
	if st.transcriptSize+len(chunk) > acpMaxTranscriptBytes {
		// Single block itself exceeded 8 MiB: retain trailing half of block text.
		keep := max(0, acpMaxTranscriptBytes/2-len(chunk))
		cur := blk.Text.String()
		if keep < len(cur) {
			tail := cur[len(cur)-keep:]
			st.transcriptSize = max(0, st.transcriptSize-len(cur)+len(tail))
			blk.Text.Reset()
			blk.Text.WriteString("…[earlier output trimmed]\n")
			blk.Text.WriteString(tail)
		}
	}
	blk.Text.WriteString(chunk)
	blk.Rev++
	st.transcriptSize += len(chunk)
}

func (a *App) appendACPUserBlock(promptText string, chips []string) {
	blk := a.newACPBlock(acpBlockUser)
	blk.Text.WriteString(promptText)
	blk.Chips = chips
	blk.Rev++
}

func (a *App) appendACPSystemBlock(msg string) {
	kind := "info"
	low := strings.ToLower(msg)
	switch {
	case strings.Contains(low, "error") || strings.Contains(low, "fail") || strings.Contains(low, "blocked"):
		kind = "error"
	case strings.Contains(low, "checkpoint"):
		kind = "checkpoint"
	case strings.Contains(low, "compact"):
		kind = "compaction"
	case strings.HasPrefix(low, "mcp "):
		kind = "mcp"
	case strings.HasPrefix(low, "skill "):
		kind = "skill"
	}
	a.appendACPSystemBlockKind(kind, msg)
}

func (a *App) appendACPSystemBlockKind(kind, msg string) {
	blk := a.newACPBlock(acpBlockSystem)
	blk.SystemKind = kind
	blk.Text.WriteString(msg)
	blk.Rev++
}

func (a *App) scheduleACPRender() {
	if a.acp == nil {
		return
	}
	if a.acp.renderDue.IsZero() {
		a.acp.renderDue = time.Now().Add(acpRenderDebounce)
	}
}

func (a *App) nextACPWake() time.Time {
	var due time.Time
	add := func(t time.Time) {
		if !t.IsZero() && (due.IsZero() || t.Before(due)) {
			due = t
		}
	}
	inADE := a.inADEMode()
	for _, l := range a.allACPLanes() {
		st := l.ACP
		if st == nil {
			continue
		}
		add(st.renderDue)
		if st.turnActive && (st.open || inADE) {
			nextAnim := st.lastAnimTick.Add(acpAnimTickInterval)
			if st.lastAnimTick.IsZero() {
				nextAnim = time.Now().Add(acpAnimTickInterval)
			}
			add(nextAnim)
		}
	}
	return due
}

func (a *App) flushACPScheduled(now time.Time) {
	dirty := false
	inADE := a.inADEMode()
	for _, l := range a.allACPLanes() {
		st := l.ACP
		if st == nil {
			continue
		}
		if !st.renderDue.IsZero() && !now.Before(st.renderDue) {
			st.renderDue = zeroTime
			dirty = true
		}
		if st.turnActive && (st.open || inADE) {
			if st.lastAnimTick.IsZero() || !now.Before(st.lastAnimTick.Add(acpAnimTickInterval)) {
				st.lastAnimTick = now
				st.animFrame++
				// Invalidate active streaming thoughts and running tool cards so live duration & spinner tick cleanly.
				for _, blk := range st.blocks {
					if (blk.Kind == acpBlockThought && blk.Streaming) ||
						(blk.Kind == acpBlockToolCall && (blk.Status == "in_progress" || blk.Status == "pending")) {
						blk.Rev++
					}
				}
				dirty = true
			}
		}
	}
	if dirty {
		a.invalidate()
	}
}

func shortID(s string) string {
	s = strings.TrimSpace(s)
	if len(s) <= 10 {
		return s
	}
	return s[:10]
}

func containsString(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}

func tailLines(s string, maxLines int) string {
	if s == "" || maxLines <= 0 {
		return ""
	}
	lines := strings.Split(strings.TrimRight(strings.ReplaceAll(s, "\r\n", "\n"), "\n"), "\n")
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	return strings.Join(lines, "\n")
}

func sameCanonicalPath(aPath, bPath string) bool {
	if aPath == "" || bPath == "" {
		return false
	}
	if filepath.Clean(aPath) == filepath.Clean(bPath) {
		return true
	}
	return canonicalFSPath(aPath) == canonicalFSPath(bPath)
}

// applyEditsToDoc applies non-overlapping text edits onto any target document
// (preserving Undo history and updating views, highlights, and LSP sync).
func (a *App) applyEditsToDoc(d *editor.Document, edits []text.Edit) bool {
	if d == nil || d.Buffer == nil || len(edits) == 0 {
		return false
	}
	var activeV *editor.View
	for _, p := range a.editorPanes() {
		if v := p.ViewCache[d]; v != nil {
			activeV = v
			break
		}
	}
	var before, after []text.Selection
	if activeV != nil {
		before = append([]text.Selection(nil), activeV.Selections...)
		after = append([]text.Selection(nil), before...)
		for i, s := range after {
			after[i] = text.Selection{Anchor: mapOffset(s.Anchor, edits), Head: mapOffset(s.Head, edits)}
		}
	}
	if !d.Buffer.Apply(edits, before, after) {
		return false
	}
	if activeV != nil {
		activeV.Selections = after
	}
	a.changed(d)
	return true
}
