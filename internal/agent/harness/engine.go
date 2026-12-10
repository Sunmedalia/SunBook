package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"sunbook/internal/acp"
	"sunbook/internal/agent"
	"sunbook/internal/agent/llm"
	"sunbook/internal/agent/skills"
	"sunbook/internal/agent/tools"
	"sunbook/internal/config"
)

// EventKind categorizes real-time Harness lifecycle events streamed to UI / CLI / ACP server.
type EventKind uint8

const (
	EventTurnStart EventKind = iota
	EventTextDelta
	EventThinkingDelta
	EventThinkingDone
	EventPlanUpdate
	EventToolStart
	EventToolUpdate
	EventToolDone
	EventSubagentStart
	EventSubagentDone
	EventUsageUpdate
	EventModeChanged
	EventCompacted
	EventCheckpointCreated
	EventMCPStatusChanged
	EventSystemNotice
	EventTurnDone
	// EventUserMessageInjected reports a queued steering / follow-up user
	// message delivered into the running turn (SystemKind = "steering" | "follow_up").
	EventUserMessageInjected
)

// Event carries one streaming harness notification.
type Event struct {
	Kind             EventKind
	TurnID           string
	MessageID        string
	Text             string
	Title            string
	ToolCallID       string
	ToolName         string
	ToolKind         string
	Status           string // "pending" | "in_progress" | "completed" | "failed"
	RawInput         json.RawMessage
	DurationMs       int64
	SpillPath        string
	MCPServer        string
	SystemKind       string // "info" | "notice" | "error" | "checkpoint" | "compaction" | "skill" | "mcp"
	Redacted         bool
	Locations        []acp.ToolCallLocation
	Diffs            []tools.FileDiff
	TermTail         string
	Plan             []acp.PlanEntry
	Mode             string
	SubagentID       string
	SubagentRole     string
	CheckpointID     string
	Usage            *llm.Usage
	TotalUsage       *llm.Usage
	LastPromptTokens int
	ContextWindow    int
	MCPServers       []tools.MCPServerStatus
	StopReason       string
	IsError          bool
	Labels           []string // context chip labels for EventUserMessageInjected
}

// Options configures a Harness Session.
type Options struct {
	AgentName     string
	WorkspaceKey  string
	SessionID     string
	SessionDir    string // optional override for tests
	CheckpointDir string // optional override for tests
	ScratchDir    string // optional override for tests
	ConfigDir     string // directory containing config.json (used for user skills)
	HomeDir       string // optional override for tests
	Config        config.NativeAgentConfig
	MCPSecrets    map[string]config.BoundMCPSecret
	// WorkspaceMCPTrusted controls whether project-level .sunbook/mcp.json and
	// .mcp.json servers may be discovered and launched. Defaults to false unless
	// explicitly granted by a trusted TUI workspace, saved trustedFolders match,
	// or explicit CLI opt-in.
	WorkspaceMCPTrusted bool
	ProviderID          string
	ProviderCfg         config.LLMProviderConfig
	Provider            llm.Provider
	Model               string
	SubagentProvider    llm.Provider
	SubagentModel       string
	Host                agent.HostEnv
	Registry            *tools.Registry
	OnEvent             func(Event)
}

// ErrSessionBusy is returned by Prompt when another turn is already running
// on the same Session; turns must be strictly serialized per session.
var ErrSessionBusy = errors.New("harness: a prompt turn is already running for this session")

// Session owns the full stateful Agent Harness runtime for one workspace conversation.
type Session struct {
	mu                  sync.Mutex
	emitMu              sync.Mutex // serializes onEvent callbacks (tools may run in parallel)
	busy                atomic.Bool
	agentName           string
	workspaceKey        string
	sessionDir          string
	checkpointDir       string
	scratchDir          string
	ownsScratch         bool
	configDir           string
	homeDir             string
	cfg                 config.NativeAgentConfig
	mcpSecrets          map[string]config.BoundMCPSecret
	workspaceMCPTrusted bool
	mcpAllocRev         uint64
	mcpAppliedConfigRev uint64
	closed              bool
	sessionCtx          context.Context
	sessionCancel       context.CancelFunc
	providerID          string
	providerCfg         config.LLMProviderConfig
	provider            llm.Provider
	model               string
	modelInfo           llm.ModelInfo
	subagentProvider    llm.Provider
	subagentModel       string
	mode                string
	reasoningEffort     string
	host                agent.HostEnv
	registry            *tools.Registry
	store               *SessionStore
	checkpoints         *CheckpointStore
	hooks               *HookRunner
	mcpMgr              *tools.MCPManager
	skillsCatalog       *skills.Catalog
	onEvent             func(Event)

	projectMem            ProjectMemory
	projectMemLoaded      bool
	repoMapCache          string
	repoMapAt             time.Time
	microCompactCutoff    int
	lastPromptMsgCount    int
	lastCompactedMsgCount int

	totalUsage       llm.Usage
	lastPromptTokens int
	turnSeq          atomic.Uint64
	activeCancel     context.CancelFunc

	// Pi-style mid-run input queues (guarded by mu).
	acceptingQueue bool
	steeringQueue  []QueuedInput
	followUpQueue  []QueuedInput

	// turnCostNano tracks total estimated spend (main model + AutoCompact +
	// subagents) for the active request so maxCostUSDPerTurn is enforced
	// uniformly across every model call.
	turnCostNano atomic.Int64
}

func (s *Session) costBudgetExceeded(maxCostUSD float64) bool {
	return maxCostUSD > 0 && float64(s.turnCostNano.Load())/1e9 >= maxCostUSD
}

func (s *Session) effectiveMaxCostUSD() float64 {
	s.mu.Lock()
	v := s.cfg.MaxCostUSDPerTurn
	s.mu.Unlock()
	return v
}

// NewSession initializes a Native Agent Harness Session with persistent JSONL
// tree storage, checkpointing, hooks, and IDE-native ACI tools.
func NewSession(opts Options) (*Session, error) {
	if opts.Host == nil {
		return nil, errors.New("harness: HostEnv is required")
	}
	if opts.AgentName == "" {
		opts.AgentName = "SunBook Native"
	}
	wsKey := opts.WorkspaceKey
	if wsKey == "" {
		wsKey = opts.Host.WorkspaceRoot()
	}
	store, err := OpenSessionStore(opts.SessionDir, wsKey, opts.SessionID)
	if err != nil {
		return nil, err
	}
	cpStore, err := NewCheckpointStore(opts.CheckpointDir, wsKey, store.SessionID())
	if err != nil {
		return nil, err
	}
	scratch := opts.ScratchDir
	ownsScratch := false
	if scratch == "" {
		scratch = filepath.Join(scratchBaseDir(), store.SessionID())
		ownsScratch = true
	}
	reg := opts.Registry
	if reg == nil {
		reg = tools.DefaultRegistry()
	}
	mode := opts.Config.EffectiveMode()
	if opts.Host.ReadOnly() && config.IsWritableMode(mode) {
		mode = "plan"
	}
	sessCtx, sessCancel := context.WithCancel(context.Background())
	s := &Session{
		agentName:           opts.AgentName,
		workspaceKey:        wsKey,
		sessionDir:          opts.SessionDir,
		checkpointDir:       opts.CheckpointDir,
		scratchDir:          scratch,
		ownsScratch:         ownsScratch,
		configDir:           opts.ConfigDir,
		homeDir:             opts.HomeDir,
		cfg:                 config.CloneNativeAgentConfig(opts.Config),
		mcpSecrets:          config.CloneAgentMCPSecrets(opts.MCPSecrets),
		workspaceMCPTrusted: opts.WorkspaceMCPTrusted,
		sessionCtx:          sessCtx,
		sessionCancel:       sessCancel,
		providerID:          opts.ProviderID,
		providerCfg:         opts.ProviderCfg,
		provider:            opts.Provider,
		model:               opts.Model,
		modelInfo:           llm.ResolveModelInfoWithOverrides(opts.Model, opts.ProviderCfg, opts.Config.ContextWindow, opts.Config.MaxOutputTokens),
		subagentProvider:    opts.SubagentProvider,
		subagentModel:       opts.SubagentModel,
		mode:                mode,
		reasoningEffort:     opts.Config.ReasoningEffort,
		host:                opts.Host,
		registry:            reg,
		store:               store,
		checkpoints:         cpStore,
		hooks:               NewHookRunner(opts.Host.WorkspaceRoot(), opts.Host.ReadOnly(), opts.Host.IsRemote(), opts.Config.Hooks),
		onEvent:             opts.OnEvent,
	}
	s.mcpMgr = tools.NewMCPManager(reg, agent.ProviderSecretEnvNames(opts.Config), func(statuses []tools.MCPServerStatus) {
		s.emit(Event{Kind: EventMCPStatusChanged, MCPServers: statuses})
	})
	return s, nil
}

// AllocateMCPRevision allocates the next monotonic MCP config revision for this session.
// Callers submitting async MCP startup or reconcile tasks should allocate a revision on
// the submitting thread before spawning a goroutine so slower workspace discovery can
// never overwrite a newer configuration snapshot.
func (s *Session) AllocateMCPRevision() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mcpAllocRev++
	return s.mcpAllocRev
}

type combinedSessionContext struct {
	context.Context
	caller context.Context
}

func (c combinedSessionContext) Err() error {
	if c.caller != nil {
		if err := c.caller.Err(); err != nil {
			return err
		}
	}
	return c.Context.Err()
}

func (s *Session) deriveSessionContext(ctx context.Context) (context.Context, func()) {
	s.mu.Lock()
	base := s.sessionCtx
	s.mu.Unlock()
	if base == nil {
		if ctx == nil {
			return context.Background(), func() {}
		}
		return ctx, func() {}
	}
	runCtx, cancel := context.WithCancel(base)
	if ctx == nil {
		return runCtx, cancel
	}
	stopAfter := context.AfterFunc(ctx, cancel)
	if ctx.Err() != nil {
		cancel()
	}
	return combinedSessionContext{Context: runCtx, caller: ctx}, func() {
		stopAfter()
		cancel()
	}
}

// ConnectMCPServers attaches configured global MCP servers and, only when the
// workspace is explicitly trusted for project MCP execution, workspace-declared
// .sunbook/mcp.json / .mcp.json servers.
func (s *Session) ConnectMCPServers(ctx context.Context) []string {
	rev := s.AllocateMCPRevision()
	notes, _ := s.ConnectMCPServersWithRevision(ctx, rev)
	return notes
}

// ConnectMCPServersWithRevision connects MCP servers using a caller-allocated monotonic
// revision. Stale revisions and closed/cancelled sessions are rejected before updating
// MCPManager state.
func (s *Session) ConnectMCPServersWithRevision(ctx context.Context, rev uint64) ([]string, bool) {
	if s.host.ReadOnly() {
		return nil, false
	}
	s.mu.Lock()
	if s.closed || (rev > 0 && rev < s.mcpAllocRev) {
		s.mu.Unlock()
		return nil, false
	}
	if rev == 0 {
		s.mcpAllocRev++
		rev = s.mcpAllocRev
	}
	globalMCP := config.CloneMCPServersMap(s.cfg.MCPServers)
	secrets := config.CloneAgentMCPSecrets(s.mcpSecrets)
	trustWS := s.workspaceMCPTrusted
	s.mu.Unlock()

	runCtx, stop := s.deriveSessionContext(ctx)
	defer stop()
	if runCtx.Err() != nil {
		return nil, false
	}
	var wsMCP []config.DiscoveredMCPServer
	if trustWS {
		wsMCP = tools.DiscoverWorkspaceMCP(runCtx, s.host.Backend(), s.host.WorkspaceRoot(), s.host.IsRemote())
	}
	s.mu.Lock()
	stale := s.closed || runCtx.Err() != nil || (rev > 0 && rev < s.mcpAllocRev)
	s.mu.Unlock()
	if stale || s.host.ReadOnly() {
		return nil, false
	}
	merged := config.MergeMCPServers(globalMCP, wsMCP)
	return s.mcpMgr.ReconcileWithRevision(runCtx, rev, merged, secrets)
}

// ReconcileMCPServers hot-reloads MCP server connections without restarting the session.
func (s *Session) ReconcileMCPServers(ctx context.Context, cfg config.NativeAgentConfig, mcpSecrets map[string]config.BoundMCPSecret) []string {
	rev := s.AllocateMCPRevision()
	notes, _ := s.ReconcileMCPServersWithRevision(ctx, rev, cfg, mcpSecrets)
	return notes
}

// ReconcileMCPServersWithRevision hot-reloads MCP server connections using a monotonic
// revision so out-of-order background reloads or post-Close discoveries are discarded.
func (s *Session) ReconcileMCPServersWithRevision(ctx context.Context, rev uint64, cfg config.NativeAgentConfig, mcpSecrets map[string]config.BoundMCPSecret) ([]string, bool) {
	clonedMCP := config.CloneMCPServersMap(cfg.MCPServers)
	clonedSecrets := config.CloneAgentMCPSecrets(mcpSecrets)
	s.mu.Lock()
	if s.closed || (rev > 0 && rev < s.mcpAllocRev) {
		s.mu.Unlock()
		return nil, false
	}
	if rev == 0 {
		s.mcpAllocRev++
		rev = s.mcpAllocRev
	}
	if rev >= s.mcpAppliedConfigRev {
		s.mcpAppliedConfigRev = rev
		s.cfg.MCPServers = clonedMCP
		s.mcpSecrets = clonedSecrets
	}
	trustWS := s.workspaceMCPTrusted
	s.mu.Unlock()

	runCtx, stop := s.deriveSessionContext(ctx)
	defer stop()
	if runCtx.Err() != nil {
		return nil, false
	}
	if s.host.ReadOnly() {
		return s.mcpMgr.ReconcileWithRevision(runCtx, rev, nil, nil)
	}
	var wsMCP []config.DiscoveredMCPServer
	if trustWS {
		wsMCP = tools.DiscoverWorkspaceMCP(runCtx, s.host.Backend(), s.host.WorkspaceRoot(), s.host.IsRemote())
	}
	s.mu.Lock()
	stale := s.closed || runCtx.Err() != nil || (rev > 0 && rev < s.mcpAllocRev)
	s.mu.Unlock()
	if stale {
		return nil, false
	}
	if s.host.ReadOnly() {
		return s.mcpMgr.ReconcileWithRevision(runCtx, rev, nil, nil)
	}
	merged := config.MergeMCPServers(clonedMCP, wsMCP)
	return s.mcpMgr.ReconcileWithRevision(runCtx, rev, merged, clonedSecrets)
}

// SetMCPHTTPTransport overrides the HTTP transport used by managed HTTP MCP servers (primarily for tests).
func (s *Session) SetMCPHTTPTransport(rt http.RoundTripper) {
	if s.mcpMgr != nil {
		s.mcpMgr.SetHTTPTransport(rt)
	}
}

// ReconnectMCPServer reconnects one managed MCP server by ID.
func (s *Session) ReconnectMCPServer(ctx context.Context, serverID string) (string, error) {
	if s.host.ReadOnly() {
		return "", errors.New("workspace is read-only")
	}
	return s.mcpMgr.ReconnectOne(ctx, serverID)
}

// DisconnectMCPServer disconnects one managed MCP server by ID.
func (s *Session) DisconnectMCPServer(serverID string) {
	s.mcpMgr.DisconnectOne(serverID)
}

// MCPStatus returns live status snapshots for all configured MCP servers.
func (s *Session) MCPStatus() []tools.MCPServerStatus {
	if s.mcpMgr == nil {
		return nil
	}
	return s.mcpMgr.Snapshot()
}

// MCPResources returns all resources exposed by connected MCP servers.
func (s *Session) MCPResources() []tools.MCPResourceDescriptor {
	if s.mcpMgr == nil {
		return nil
	}
	return s.mcpMgr.AllResources()
}

// MCPPrompts returns all prompt templates exposed by connected MCP servers.
func (s *Session) MCPPrompts() []tools.MCPPromptDescriptor {
	if s.mcpMgr == nil {
		return nil
	}
	return s.mcpMgr.AllPrompts()
}

// ReadMCPResource reads a resource URI from a connected MCP server.
func (s *Session) ReadMCPResource(ctx context.Context, serverID, uri string) (string, string, error) {
	if s.mcpMgr == nil {
		return "", "", tools.ErrMCPNotConnected
	}
	return s.mcpMgr.ReadResource(ctx, serverID, uri)
}

// GetMCPPrompt retrieves an expanded prompt from a connected MCP server.
func (s *Session) GetMCPPrompt(ctx context.Context, serverID, name string, args map[string]string) (string, error) {
	if s.mcpMgr == nil {
		return "", tools.ErrMCPNotConnected
	}
	return s.mcpMgr.GetPrompt(ctx, serverID, name, args)
}

// Skills returns discovered skills for this session, lazily scanning on first access.
func (s *Session) Skills(ctx context.Context) []skills.Skill {
	return s.ensureSkillsCatalog(ctx).All()
}

// ReloadSkills rescans all skill directories and refreshes cached project memory.
func (s *Session) ReloadSkills(ctx context.Context, skillsCfg config.NativeSkillsConfig) []skills.Skill {
	s.mu.Lock()
	s.cfg.Skills = skillsCfg
	s.skillsCatalog = nil
	s.projectMemLoaded = false
	s.mu.Unlock()
	return s.ensureSkillsCatalog(ctx).All()
}

// LoadSkillBody loads the full body of an enabled skill by ID or name for explicit
// user invocations (/skill, /<skill-name>, @skill:).
func (s *Session) LoadSkillBody(ctx context.Context, name string) (skills.LoadedSkill, error) {
	return s.loadSkillBody(ctx, name, false)
}

// LoadSkillBodyForModel loads an enabled skill for an autonomous model tool call
// (load_skill), enforcing frontmatter disable-model-invocation restrictions.
func (s *Session) LoadSkillBodyForModel(ctx context.Context, name string) (skills.LoadedSkill, error) {
	return s.loadSkillBody(ctx, name, true)
}

func (s *Session) loadSkillBody(ctx context.Context, name string, forModel bool) (skills.LoadedSkill, error) {
	cat := s.ensureSkillsCatalog(ctx)
	sk, ok := cat.Find(name)
	if !ok {
		if dis, exists := cat.FindAny(name); exists && dis.Disabled {
			return skills.LoadedSkill{}, fmt.Errorf("skill %q is disabled in configuration", dis.ID)
		}
		return skills.LoadedSkill{}, fmt.Errorf("unknown skill %q", name)
	}
	if forModel && sk.DisableModelInvocation {
		return skills.LoadedSkill{}, fmt.Errorf("skill %q disables model invocation and must be invoked explicitly by the user (/skill %s)", sk.ID, sk.ID)
	}
	return skills.LoadBody(ctx, s.host.Backend(), sk)
}

func (s *Session) ensureSkillsCatalog(ctx context.Context) *skills.Catalog {
	s.mu.Lock()
	if s.skillsCatalog != nil {
		cat := s.skillsCatalog
		s.mu.Unlock()
		return cat
	}
	cfg := config.CloneNativeAgentConfig(s.cfg).Skills
	cfgDir := s.configDir
	homeDir := s.homeDir
	s.mu.Unlock()

	cat := skills.Discover(ctx, skills.DiscoverOptions{
		WorkspaceRoot: s.host.WorkspaceRoot(),
		IsRemote:      s.host.IsRemote(),
		Backend:       s.host.Backend(),
		ConfigDir:     cfgDir,
		HomeDir:       homeDir,
		Config:        cfg,
	})
	s.mu.Lock()
	s.skillsCatalog = cat
	s.mu.Unlock()
	return cat
}

func (s *Session) Close() {
	s.mu.Lock()
	s.closed = true
	cancel := s.sessionCancel
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.Cancel()
	if s.mcpMgr != nil {
		s.mcpMgr.CloseAll()
	}
	if s.ownsScratch && isStrictChild(scratchBaseDir(), s.scratchDir) {
		_ = os.RemoveAll(s.scratchDir)
	}
}

func scratchBaseDir() string {
	return filepath.Join(os.TempDir(), "sunbook-agent-scratch")
}

// isStrictChild reports whether child lies strictly inside base (never base itself).
func isStrictChild(base, child string) bool {
	if base == "" || child == "" {
		return false
	}
	rel, err := filepath.Rel(filepath.Clean(base), filepath.Clean(child))
	if err != nil || rel == "." || filepath.IsAbs(rel) {
		return false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	for _, seg := range strings.Split(filepath.ToSlash(rel), "/") {
		if seg == ".." {
			return false
		}
	}
	return true
}

func (s *Session) SessionID() string { return s.Store().SessionID() }

// Busy reports whether a prompt turn is currently running.
func (s *Session) Busy() bool { return s.busy.Load() }
func (s *Session) Mode() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mode
}
func (s *Session) Model() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.model
}
func (s *Session) ProviderID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.providerID
}

func (s *Session) SetMode(mode string) error {
	m, ok := config.NormalizeAgentMode(mode)
	if !ok || m == "" {
		return fmt.Errorf("unknown mode %q (expected auto, plan, bypass, ask, or review)", mode)
	}
	if s.host.ReadOnly() && config.IsWritableMode(m) {
		return fmt.Errorf("cannot enter %s mode in a read-only workspace", m)
	}
	s.mu.Lock()
	s.mode = m
	s.mu.Unlock()
	s.emit(Event{Kind: EventModeChanged, Mode: m})
	return nil
}

func (s *Session) SetProviderModel(providerID string, cfg config.LLMProviderConfig, provider llm.Provider, model string) {
	s.mu.Lock()
	s.providerID = providerID
	s.providerCfg = cfg
	s.provider = provider
	s.model = model
	s.modelInfo = llm.ResolveModelInfoWithOverrides(model, cfg, s.cfg.ContextWindow, s.cfg.MaxOutputTokens)
	win := s.modelInfo.ContextWindow
	tot := s.totalUsage
	lastP := s.lastPromptTokens
	s.mu.Unlock()
	tCopy := tot
	s.emit(Event{
		Kind:             EventUsageUpdate,
		TotalUsage:       &tCopy,
		LastPromptTokens: lastP,
		ContextWindow:    win,
	})
}

// runtimeConfigSnapshot returns a deep-cloned, immutable snapshot of s.cfg under s.mu.
func (s *Session) runtimeConfigSnapshot() config.NativeAgentConfig {
	s.mu.Lock()
	snap := config.CloneNativeAgentConfig(s.cfg)
	s.mu.Unlock()
	return snap
}

// UpdateRuntimeConfig hot-applies context window, max output, and AutoCompact
// settings to a live session without restarting or losing prompt cache state.
func (s *Session) UpdateRuntimeConfig(naCfg config.NativeAgentConfig, provCfg config.LLMProviderConfig) {
	cloned := config.CloneNativeAgentConfig(naCfg)
	s.mu.Lock()
	s.cfg.ContextWindow = cloned.ContextWindow
	s.cfg.MaxOutputTokens = cloned.MaxOutputTokens
	s.cfg.AutoCompact = cloned.AutoCompact
	s.cfg.CompactionThreshold = cloned.CompactionThreshold
	s.cfg.MaxStepsPerTurn = cloned.MaxStepsPerTurn
	s.cfg.MaxCostUSDPerTurn = cloned.MaxCostUSDPerTurn
	s.cfg.AutoLSPVerify = cloned.AutoLSPVerify
	s.cfg.EnableRepoMap = cloned.EnableRepoMap
	s.cfg.SandboxCommands = cloned.SandboxCommands
	s.cfg.SensitiveFilePolicy = cloned.SensitiveFilePolicy
	s.cfg.RequireCommandPermission = cloned.RequireCommandPermission
	s.providerCfg = provCfg
	s.modelInfo = llm.ResolveModelInfoWithOverrides(s.model, provCfg, s.cfg.ContextWindow, s.cfg.MaxOutputTokens)
	win := s.modelInfo.ContextWindow
	tot := s.totalUsage
	lastP := s.lastPromptTokens
	s.mu.Unlock()
	tCopy := tot
	s.emit(Event{
		Kind:             EventUsageUpdate,
		TotalUsage:       &tCopy,
		LastPromptTokens: lastP,
		ContextWindow:    win,
	})
}

// SetContextWindow overrides the active session's context window and max output
// tokens immediately without rebuilding the session.
func (s *Session) SetContextWindow(contextWindow, maxOutput int) {
	s.mu.Lock()
	if contextWindow > 0 {
		s.cfg.ContextWindow = contextWindow
		s.modelInfo.ContextWindow = contextWindow
	}
	if maxOutput > 0 {
		s.cfg.MaxOutputTokens = maxOutput
		s.modelInfo.MaxOutputTokens = maxOutput
	}
	win := s.modelInfo.ContextWindow
	tot := s.totalUsage
	lastP := s.lastPromptTokens
	s.mu.Unlock()
	tCopy := tot
	s.emit(Event{
		Kind:             EventUsageUpdate,
		TotalUsage:       &tCopy,
		LastPromptTokens: lastP,
		ContextWindow:    win,
	})
}

func (s *Session) SetReasoningEffort(effort string) {
	s.mu.Lock()
	s.reasoningEffort = strings.ToLower(strings.TrimSpace(effort))
	s.mu.Unlock()
}

func (s *Session) Telemetry() (total llm.Usage, lastPrompt int, ctxWindow int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.totalUsage, s.lastPromptTokens, s.modelInfo.ContextWindow
}

func (s *Session) Checkpoints() []Checkpoint {
	return s.cps().List()
}

// Store returns the active session store (swapped by /fork), safe for concurrent use.
func (s *Session) Store() *SessionStore {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.store
}

func (s *Session) cps() *CheckpointStore {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.checkpoints
}

func (s *Session) Cancel() {
	s.mu.Lock()
	cancel := s.activeCancel
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// AvailableModes returns the ACP-compatible primary mode list for UI mode switchers.
func AvailableModes(current string) *acp.SessionModeState {
	if norm, ok := config.NormalizeAgentMode(current); ok && norm != "" {
		current = norm
	}
	return &acp.SessionModeState{
		CurrentModeID: current,
		AvailableModes: []acp.SessionMode{
			{ID: "auto", Name: "Auto", Description: "Read, edit files, and run approved commands"},
			{ID: "plan", Name: "Plan", Description: "Read-only research & structured implementation plan"},
			{ID: "ask", Name: "Ask", Description: "Strictly read-only Q&A using path-guarded read, search, Git & LSP tools"},
			{ID: "bypass", Name: "Bypass", Description: "Auto-approve all workspace commands & edits (skips prompts)"},
		},
	}
}

// AvailableCommands advertises built-in harness slash commands for the composer picker.
func AvailableCommands() []acp.AvailableCommand {
	return []acp.AvailableCommand{
		{Name: "auto", Description: "Switch to Auto editing mode"},
		{Name: "plan", Description: "Switch to read-only Plan mode"},
		{Name: "bypass", Description: "Switch to Bypass mode (skip confirmation prompts in workspace)"},
		{Name: "ask", Description: "Switch to read-only Ask mode"},
		{Name: "review", Description: "Switch to read-only Review mode"},
		{Name: "compact", Description: "Compact conversation context: /compact [focus]"},
		{Name: "context", Description: "Show or set context window size: /context [e.g. 200k, 1m]"},
		{Name: "checkpoint", Description: "List workspace checkpoints captured this session"},
		{Name: "rewind", Description: "Rewind files & conversation to the latest (or specified) checkpoint"},
		{Name: "fork", Description: "Fork conversation into a new session branch from current state"},
		{Name: "cost", Description: "Show token usage, KV cache hit rate, and estimated cost"},
		{Name: "skills", Description: "List discovered workspace and user skills"},
		{Name: "skill", Description: "Invoke an enabled skill: /skill <name> [instructions]"},
		{Name: "mcp", Description: "Show MCP servers, connected tools, resources, and prompts"},
		{Name: "init", Description: "Generate a project AGENTS.md guide from the current codebase"},
	}
}

// Prompt executes one user turn (including slash commands, multi-step tool loop,
// automatic LSP verification, compaction, checkpoints, guardrails, and hooks).
func (s *Session) Prompt(parent context.Context, userPrompt string, extraContext []string, focusPaths []string) (string, error) {
	if !s.busy.CompareAndSwap(false, true) {
		return "error", ErrSessionBusy
	}
	defer s.busy.Store(false)
	ctx, cancel := context.WithCancel(parent)
	s.mu.Lock()
	s.activeCancel = cancel
	s.mu.Unlock()
	defer func() {
		cancel()
		s.mu.Lock()
		s.activeCancel = nil
		s.mu.Unlock()
	}()

	trimmed := strings.TrimSpace(userPrompt)
	if strings.HasPrefix(trimmed, "/") {
		handled, rewritePrompt, stopReason, err := s.handleSlashCommand(ctx, trimmed)
		if handled {
			return stopReason, err
		}
		if rewritePrompt != "" {
			userPrompt = rewritePrompt
		}
	}

	s.mu.Lock()
	provider := s.provider
	model := s.model
	mode := s.mode
	effort := s.reasoningEffort
	modelInfo := s.modelInfo
	providerID := s.providerID
	s.mu.Unlock()

	if provider == nil || strings.TrimSpace(model) == "" {
		return "error", errors.New("no LLM provider or model configured; open Configure Native Agent to set a provider and API key")
	}

	// /fork (handled above) may have swapped the store; pin it for this turn.
	store := s.Store()
	checkpoints := s.cps()

	turnID := fmt.Sprintf("turn-%d", s.turnSeq.Add(1))
	beforeNodeID := store.LeafID()
	checkpoints.BeginTurn(turnID, summarizeLabel(userPrompt), beforeNodeID)
	s.emit(Event{Kind: EventTurnStart, TurnID: turnID, Mode: mode})

	// Assemble user message (context blocks + prompt text).
	var userParts []llm.ContentPart
	for _, cb := range extraContext {
		if strings.TrimSpace(cb) != "" {
			userParts = append(userParts, llm.ContentPart{Type: "text", Text: cb})
		}
	}
	userParts = append(userParts, llm.ContentPart{Type: "text", Text: userPrompt})
	userMsg := llm.Message{Role: llm.RoleUser, Parts: userParts}
	// failTurn aborts the turn with an error event, still committing any file
	// baselines so the user can /rewind partial edits.
	failTurn := func(err error) (string, error) {
		if cp, cerr := checkpoints.CommitTurn(); cerr == nil && cp != nil {
			s.emit(Event{Kind: EventCheckpointCreated, TurnID: turnID, CheckpointID: cp.ID,
				Text: fmt.Sprintf("Checkpoint %s saved (%d file(s))", cp.ID, len(cp.Files))})
		}
		s.emit(Event{Kind: EventTurnDone, TurnID: turnID, StopReason: "error", IsError: true, Text: err.Error()})
		return "error", err
	}

	if _, err := store.Append(SessionNode{
		Kind:     NodeMessage,
		Mode:     mode,
		Provider: providerID,
		Model:    model,
		Message:  &userMsg,
	}); err != nil {
		return failTurn(fmt.Errorf("persist user message: %w", err))
	}

	// Lazily load project memory and session-pinned Tree-sitter Repo Map.
	// Deliberately ignore ephemeral active-tab focusPaths so the static system
	// prefix stays byte-identical across turns and preserves provider KV caches.
	_ = focusPaths
	pm := s.ensureProjectMemory(ctx)
	cfgSnap := s.runtimeConfigSnapshot()
	repoMap := ""
	if cfgSnap.EffectiveEnableRepoMap() {
		repoMap = s.ensureRepoMap(ctx)
	}

	doom := &DoomLoopDetector{}
	var (
		editedAnyFile     bool
		ranVerification   bool
		verifyNudged      bool
		stopReason        = acp.StopReasonEndTurn
		overflowRetried   bool
		streamRetries     int
		stage2Compactions int
		compactionNudged  bool
		llmCalls          int
	)

	// injectQueued persists queued steering / follow-up input as a user message
	// and resets loop guardrails so the agent starts fresh in the new direction.
	// If persisting fails, the batch is put back at the front of its queue so the
	// accepted input (text and context) stays recoverable via ClearQueues.
	injectQueued := func(kind string, msgs []QueuedInput) error {
		m := queuedUserMessage(msgs)
		if _, err := store.Append(SessionNode{Kind: NodeMessage, Mode: mode, Provider: providerID, Model: model, Message: &m}); err != nil {
			s.requeueFront(kind, msgs)
			return fmt.Errorf("persist %s message: %w", kind, err)
		}
		for _, in := range msgs {
			s.emit(Event{Kind: EventUserMessageInjected, TurnID: turnID, SystemKind: kind, Text: in.Text, Labels: in.Labels})
		}
		doom.Reset()
		verifyNudged = false
		return nil
	}

	// Like Pi's agent loop there is no implicit step ceiling: the turn runs until
	// the model stops calling tools, the user cancels or steers, a semantic loop
	// guardrail fires, or an optional maxStepsPerTurn / maxCostUSDPerTurn budget
	// is reached. Mid-run user input is accepted via Steer / FollowUp.
	s.openQueue()
	defer s.closeQueue()
	s.turnCostNano.Store(0)

	for step := 1; ; step++ {
		if err := ctx.Err(); err != nil {
			stopReason = acp.StopReasonCancelled
			break
		}

		s.mu.Lock()
		mode = s.mode
		effort = s.reasoningEffort
		modelInfo = s.modelInfo
		cfgSnap = config.CloneNativeAgentConfig(s.cfg)
		pinnedCutoff := s.microCompactCutoff
		lastPromptTok := s.lastPromptTokens
		lastPromptMsgs := s.lastPromptMsgCount
		lastCompactedMsgs := s.lastCompactedMsgCount
		s.mu.Unlock()

		autoCompactOn := cfgSnap.EffectiveAutoCompact()
		compactRatio := cfgSnap.EffectiveCompactionThreshold()
		maxSteps := cfgSnap.EffectiveMaxSteps() // 0 = unlimited; hot-reloadable

		// Single budget gate before EVERY model request (normal continuation,
		// steering, verification nudges, retries). Undelivered steering stays
		// queued so the UI can restore it as a draft.
		if s.costBudgetExceeded(cfgSnap.MaxCostUSDPerTurn) {
			s.emit(Event{Kind: EventSystemNotice, Text: fmt.Sprintf("Turn paused: reached maxCostUSDPerTurn budget ($%.2f).", cfgSnap.MaxCostUSDPerTurn)})
			stopReason = acp.StopReasonMaxTurnRequests
			break
		}
		if maxSteps > 0 && step > maxSteps {
			s.emit(Event{Kind: EventSystemNotice, Text: fmt.Sprintf("Reached maxStepsPerTurn limit (%d). Send a follow-up prompt to continue.", maxSteps)})
			stopReason = acp.StopReasonMaxTurnRequests
			break
		}

		// Deliver every steering message queued so far right before assembling
		// the request, so a message sent during a previous injection is not
		// delayed by a round. This point always follows a complete user / tool
		// result message, so appending a user message keeps the transcript valid.
		// Repeat until empty: input can arrive while a batch is being injected.
		for steer := s.drainSteering(); len(steer) > 0; steer = s.drainSteering() {
			if err := injectQueued(queueKindSteering, steer); err != nil {
				return failTurn(err)
			}
		}

		if cfgSnap.EffectiveEnableRepoMap() && repoMap == "" {
			repoMap = s.ensureRepoMap(ctx)
		}

		sysSections := BuildSystemSections(mode, s.host, pm, repoMap)
		toolSpecs := s.registry.SpecsForMode(mode, true)
		history := store.ActiveMessages()
		compactedHistory, _ := MicroCompactUpTo(history, pinnedCutoff)
		effBudget, effMaxOut := effectiveBudgets(modelInfo)

		req := llm.StreamRequest{
			Model:           model,
			SystemSections:  sysSections,
			Messages:        compactedHistory,
			Tools:           toolSpecs,
			MaxOutputTokens: effMaxOut,
			ReasoningEffort: effort,
			SessionAffinity: store.SessionID(),
		}

		// Two-stage proactive AutoCompact calibrated against effective input budget
		// (reserving the exact output headroom sent in req.MaxOutputTokens) and
		// actual provider-reported prompt tokens.
		estTokens := llm.EstimateMessagesTokens(req)
		effectiveTokens := estTokens
		if lastPromptTok > 0 && len(compactedHistory) >= lastPromptMsgs {
			delta := 0
			for i := lastPromptMsgs; i < len(compactedHistory); i++ {
				delta += estimateSingleMessageTokens(compactedHistory[i])
			}
			if calibrated := lastPromptTok + delta; calibrated > effectiveTokens {
				effectiveTokens = calibrated
			}
		}
		threshold := int(float64(effBudget) * compactRatio)
		if autoCompactOn && threshold > 0 && effectiveTokens > threshold && len(history) >= 4 {
			// Stage 1: Zero-cost pinned pruning of older large tool outputs if it buys meaningful headroom.
			stage1Resolved := false
			candidateCutoff := len(history) - microCompactKeepTail
			if candidateCutoff > pinnedCutoff && candidateCutoff > 0 {
				pruned, prunedCount := MicroCompactUpTo(history, candidateCutoff)
				if prunedCount > 0 {
					prunedReq := req
					prunedReq.Messages = pruned
					prunedEst := llm.EstimateMessagesTokens(prunedReq)
					if prunedEst <= int(float64(threshold)*0.85) {
						s.mu.Lock()
						s.microCompactCutoff = candidateCutoff
						s.mu.Unlock()
						req.Messages = pruned
						stage1Resolved = true
						doom.NoteContextChanged()
						saved := max(0, estTokens-prunedEst)
						s.emit(Event{
							Kind:       EventCompacted,
							TurnID:     turnID,
							SystemKind: "compaction",
							Text:       fmt.Sprintf("Pruned %d older tool output(s) to preserve context headroom (~%s tokens saved)", prunedCount, formatTokenCount(saved)),
						})
					}
				}
			}
			// Stage 2: Tail-preserving LLM structured handoff (with anti-thrash guard).
			if !stage1Resolved && len(history) != lastCompactedMsgs {
				_, cerr := s.compactInternal(ctx, "", true, false)
				if errors.Is(cerr, context.Canceled) || ctx.Err() != nil {
					stopReason = acp.StopReasonCancelled
					break
				}
				if cerr == nil {
					stage2Compactions++
					doom.NoteContextChanged()
					if cfgSnap.EffectiveEnableRepoMap() {
						repoMap = s.ensureRepoMap(ctx)
						req.SystemSections = BuildSystemSections(mode, s.host, pm, repoMap)
					}
					history = store.ActiveMessages()
					req.Messages = history
					s.mu.Lock()
					s.lastCompactedMsgCount = len(history)
					s.mu.Unlock()
				}
			}
		}

		// Stage-2 compaction itself calls the LLM; re-check the cost budget
		// before issuing the next main model request.
		if maxCost := s.effectiveMaxCostUSD(); s.costBudgetExceeded(maxCost) {
			s.emit(Event{Kind: EventSystemNotice, Text: fmt.Sprintf("Turn paused: reached maxCostUSDPerTurn budget ($%.2f).", maxCost)})
			stopReason = acp.StopReasonMaxTurnRequests
			break
		}

		// Compaction thrash guard: with no step ceiling, repeated full compactions
		// inside one turn mean the agent keeps refilling its context without
		// converging. Nudge once, then pause for the user.
		if stage2Compactions >= compactThrashHaltAt {
			s.emit(Event{Kind: EventSystemNotice, TurnID: turnID, SystemKind: "compaction", IsError: true, Text: fmt.Sprintf(
				"Turn paused: context was fully compacted %d times in this turn without converging. Review progress and send a follow-up prompt to continue.", stage2Compactions)})
			stopReason = acp.StopReasonMaxTurnRequests
			break
		}
		if stage2Compactions >= compactThrashNudgeAt && !compactionNudged {
			compactionNudged = true
			nudge := llm.Message{Role: llm.RoleUser, Parts: []llm.ContentPart{{Type: "text", Text: fmt.Sprintf(
				"Harness notice: the conversation context has been compacted %d times during this request. Converge now: summarize what is done, finish the remaining essential work with minimal additional reading, or ask the user to narrow the scope.", stage2Compactions)}}}
			if _, err := store.Append(SessionNode{Kind: NodeMessage, Mode: mode, Message: &nudge}); err != nil {
				return failTurn(fmt.Errorf("persist compaction notice: %w", err))
			}
			req.Messages = append(req.Messages, nudge)
			s.emit(Event{Kind: EventSystemNotice, TurnID: turnID, SystemKind: "compaction", Text: "Context compacted repeatedly this turn; asked the agent to converge."})
		}

		// Drain any steering that arrived while preparing the request (notably
		// during Stage-2 AutoCompact, which makes its own LLM call) and rebuild
		// req.Messages from the latest store state so it reaches this model call.
		lateSteered := false
		for steer := s.drainSteering(); len(steer) > 0; steer = s.drainSteering() {
			if err := injectQueued(queueKindSteering, steer); err != nil {
				return failTurn(err)
			}
			lateSteered = true
		}
		if lateSteered {
			s.mu.Lock()
			pinnedCutoff = s.microCompactCutoff
			s.mu.Unlock()
			history = store.ActiveMessages()
			compactedHistory, _ = MicroCompactUpTo(history, pinnedCutoff)
			req.Messages = compactedHistory
		}

		llmCalls++
		msgID := fmt.Sprintf("%s-step-%d", turnID, llmCalls)
		var (
			textBuf         strings.Builder
			thinkingParts   []llm.ContentPart // complete reasoning blocks, in stream order
			pendingCalls    []llm.ContentPart
			argErrs         []string // aligned with pendingCalls; non-empty => malformed args
			thinkingStarted time.Time
		)

		usage, stepStop, err := provider.Stream(ctx, req, func(ev llm.StreamEvent) {
			switch ev.Kind {
			case llm.EventTextDelta:
				textBuf.WriteString(ev.Text)
				s.emit(Event{Kind: EventTextDelta, TurnID: turnID, MessageID: msgID, Text: ev.Text})
			case llm.EventThinkingDelta:
				// Deltas are for live display only; persistence uses EventThinkingBlockDone.
				if ev.Text != "" {
					if thinkingStarted.IsZero() {
						thinkingStarted = time.Now()
					}
					s.emit(Event{Kind: EventThinkingDelta, TurnID: turnID, MessageID: msgID, Text: ev.Text})
				}
			case llm.EventThinkingBlockDone:
				if b := thinkingBlockPart(ev); b != nil {
					thinkingParts = append(thinkingParts, *b)
					var durMs int64
					if !thinkingStarted.IsZero() {
						durMs = time.Since(thinkingStarted).Milliseconds()
					}
					thinkingStarted = time.Time{}
					s.emit(Event{
						Kind:       EventThinkingDone,
						TurnID:     turnID,
						MessageID:  msgID,
						DurationMs: durMs,
						Redacted:   b.Type == "redacted_thinking",
					})
				}
			case llm.EventToolCallStart:
				tKind := "other"
				mcpSrv := ""
				if t, ok := s.registry.Get(ev.ToolName); ok {
					tKind = t.Kind()
					if ma, ok := t.(tools.MCPToolAdapter); ok {
						mcpSrv = ma.Desc.ServerID
					}
				}
				s.emit(Event{
					Kind:       EventToolStart,
					TurnID:     turnID,
					ToolCallID: ev.ToolCallID,
					ToolName:   ev.ToolName,
					ToolKind:   tKind,
					MCPServer:  mcpSrv,
					Title:      ev.ToolName,
					Status:     "pending",
				})
			case llm.EventToolCallDone:
				pendingCalls = append(pendingCalls, toolUsePart(ev))
				argErrs = append(argErrs, invalidArgsReason(ev))
			}
		})

		if err != nil {
			if errors.Is(err, llm.ErrContextOverflow) && !overflowRetried {
				overflowRetried = true
				s.emit(Event{Kind: EventSystemNotice, SystemKind: "compaction", Text: "Context window exceeded; running emergency structured compaction and retrying…"})
				if _, cerr := s.compactInternal(ctx, "", true, false); cerr == nil {
					stage2Compactions++
					doom.NoteContextChanged()
					repoMap = ""
					step--
					continue
				}
			}
			if errors.Is(err, context.Canceled) || ctx.Err() != nil {
				stopReason = acp.StopReasonCancelled
				break
			}
			if isRetryableStreamError(err) && streamRetries < maxStreamRetries {
				// Discard this step's partial text / thinking / tool calls (nothing was
				// persisted yet) and retry the same step.
				streamRetries++
				s.emit(Event{Kind: EventSystemNotice, TurnID: turnID, IsError: true, Text: fmt.Sprintf(
					"Model response was interrupted (%v); discarding partial output and retrying (%d/%d)…", err, streamRetries, maxStreamRetries)})
				if !sleepCtx(ctx, time.Duration(streamRetries)*streamRetryBackoff) {
					stopReason = acp.StopReasonCancelled
					break
				}
				step--
				continue
			}
			return failTurn(err)
		}

		s.turnCostNano.Add(usage.EstimatedCostNano)
		s.recordUsageWithCount(usage, usage.TotalPromptTokens(), len(req.Messages))

		// Persist assistant message node.
		aParts := append([]llm.ContentPart(nil), thinkingParts...)
		if textBuf.Len() > 0 {
			aParts = append(aParts, llm.ContentPart{Type: "text", Text: textBuf.String()})
		}
		aParts = append(aParts, pendingCalls...)
		if len(aParts) > 0 {
			aMsg := llm.Message{Role: llm.RoleAssistant, Parts: aParts}
			uCopy := usage
			if _, err := store.Append(SessionNode{
				Kind:     NodeMessage,
				Mode:     mode,
				Provider: providerID,
				Model:    model,
				Message:  &aMsg,
				Usage:    &uCopy,
			}); err != nil {
				// Never execute tool calls whose tool_use was not persisted: history would be corrupt.
				return failTurn(fmt.Errorf("persist assistant message: %w", err))
			}
		}

		// If model finished without calling tools, run verification nudge check before completing.
		if len(pendingCalls) == 0 {
			// A steering message that arrived while the model was answering takes
			// priority; the loop top applies the budget gate and delivers it.
			if s.hasSteering() {
				continue
			}
			stepCapReached := maxSteps > 0 && step >= maxSteps
			if config.IsWritableMode(mode) && editedAnyFile && !ranVerification && !verifyNudged && !stepCapReached && cfgSnap.EffectiveAutoLSPVerify() {
				if errCount := s.countWorkspaceErrors(ctx); errCount > 0 {
					verifyNudged = true
					nudgeMsg := llm.Message{
						Role: llm.RoleUser,
						Parts: []llm.ContentPart{{
							Type: "text",
							Text: fmt.Sprintf("Harness verification notice: %d active LSP error(s) remain in the workspace after your edits. Call code_intel(action=\"diagnostics\") to inspect and fix them before concluding.", errCount),
						}},
					}
					if _, err := store.Append(SessionNode{Kind: NodeMessage, Mode: mode, Message: &nudgeMsg}); err != nil {
						return failTurn(fmt.Errorf("persist verification notice: %w", err))
					}
					continue
				}
			}
			// The turn would end here: deliver queued input atomically or close the
			// queue so later Steer/FollowUp calls are rejected (never lost).
			switch kind, msgs := s.takeQueuedOrClose(); kind {
			case queueKindSteering:
				continue // delivered at the loop top after the budget gate
			case queueKindFollowUp:
				if err := injectQueued(kind, msgs); err != nil {
					return failTurn(err)
				}
				// A follow-up is a new user request: per-request budgets restart.
				step = 0
				s.turnCostNano.Store(0)
				stage2Compactions = 0
				compactionNudged = false
				continue
			}
			stopReason = mapStopReason(stepStop)
			break
		}

		// Execute tool calls: parallel for pure read-only batches, strictly serial for mutations.
		results, doomHalt, doomNotice, stepEdited, stepVerified := s.executeToolBatch(ctx, turnID, mode, cfgSnap, pendingCalls, argErrs, doom)
		if stepEdited {
			editedAnyFile = true
		}
		if stepVerified {
			ranVerification = true
		}

		toolMsg := llm.Message{Role: llm.RoleTool, Parts: results}
		if _, err := store.Append(SessionNode{Kind: NodeMessage, Mode: mode, Message: &toolMsg}); err != nil {
			return failTurn(fmt.Errorf("persist tool results: %w", err))
		}

		// Budgets are enforced by the gate at the top of the loop, before the next
		// model request. User steering supersedes guardrail halts: the human just
		// gave new direction (the gate still applies before it is delivered).
		if s.hasSteering() {
			continue
		}
		if doomHalt {
			s.emit(Event{Kind: EventSystemNotice, Text: doomNotice, IsError: true})
			stopReason = acp.StopReasonMaxTurnRequests
			break
		}
	}

	if cp, err := checkpoints.CommitTurn(); err != nil {
		s.emit(Event{Kind: EventSystemNotice, TurnID: turnID, IsError: true, Text: "Failed to save checkpoint: " + err.Error()})
	} else if cp != nil {
		if _, aerr := store.Append(SessionNode{
			Kind:         NodeCheckpoint,
			CheckpointID: cp.ID,
			Label:        cp.Label,
		}); aerr != nil {
			s.emit(Event{Kind: EventSystemNotice, TurnID: turnID, IsError: true, Text: "Failed to record checkpoint in session: " + aerr.Error()})
		}
		s.emit(Event{
			Kind:         EventCheckpointCreated,
			TurnID:       turnID,
			CheckpointID: cp.ID,
			Text:         fmt.Sprintf("Checkpoint %s saved (%d file(s))", cp.ID, len(cp.Files)),
		})
	}

	// Trigger Stop lifecycle hook (non-blocking advisory).
	if dec := s.hooks.RunEvent(ctx, "Stop", "", map[string]any{"turnId": turnID, "stopReason": stopReason, "edited": editedAnyFile}); dec.Feedback != "" {
		s.emit(Event{Kind: EventSystemNotice, Text: dec.Feedback})
	}

	s.emit(Event{Kind: EventTurnDone, TurnID: turnID, StopReason: stopReason})
	return stopReason, nil
}

func (s *Session) executeToolBatch(ctx context.Context, turnID, mode string, cfgSnap config.NativeAgentConfig, calls []llm.ContentPart, argErrs []string, doom *DoomLoopDetector) (parts []llm.ContentPart, doomHalt bool, doomNotice string, edited bool, verified bool) {
	outputs := make([]tools.ToolOutput, len(calls))
	durations := make([]time.Duration, len(calls))
	skipped := make([]bool, len(calls))
	bypass := strings.EqualFold(strings.TrimSpace(mode), "bypass")

	runOne := func(i int, call llm.ContentPart) {
		started := time.Now()
		defer func() {
			durations[i] = time.Since(started)
		}()
		// Pi-style steering: once the user queues a correction, tool calls that
		// have not started yet are skipped. Each still gets a tool_result so the
		// tool_use/tool_result pairing required by providers stays intact.
		if s.hasSteering() {
			skipped[i] = true
			outputs[i] = tools.ToolOutput{
				IsError: true,
				Title:   call.ToolName + " (skipped)",
				Text:    "Skipped due to queued user steering message.",
			}
			return
		}
		if i < len(argErrs) && argErrs[i] != "" {
			outputs[i] = invalidArgsOutput(call.ToolName, argErrs[i])
			return
		}
		t, ok := s.registry.Get(call.ToolName)
		if !ok {
			outputs[i] = tools.ToolOutput{
				IsError: true,
				Title:   call.ToolName,
				Text:    fmt.Sprintf("unknown tool %q", call.ToolName),
			}
			return
		}
		if !tools.AllowedInMode(t, mode, true) {
			outputs[i] = tools.ToolOutput{
				IsError: true,
				Title:   call.ToolName,
				Text:    fmt.Sprintf("tool %q is disabled in %s mode (read-only). Switch to auto mode via /auto (or Shift+Tab) to modify files.", call.ToolName, mode),
			}
			return
		}

		mcpSrv := ""
		if ma, ok := t.(tools.MCPToolAdapter); ok {
			mcpSrv = ma.Desc.ServerID
		}

		sensPolicy := cfgSnap.EffectiveSensitiveFilePolicy()
		reqPerm := cfgSnap.EffectiveRequireCommandPermission()
		if bypass {
			sensPolicy = "allow"
			reqPerm = false
		}

		ec := &tools.ExecContext{
			Host:                     s.host,
			Mode:                     mode,
			AgentName:                s.agentName,
			ScratchDir:               s.scratchDir,
			SensitiveFilePolicy:      sensPolicy,
			RequireCommandPermission: reqPerm,
			BypassPermissions:        bypass,
			SandboxCommands:          cfgSnap.SandboxCommands,
			AutoLSPVerify:            cfgSnap.EffectiveAutoLSPVerify(),
			AllowSubagent:            true,
			OnStreamTail: func(tail string) {
				s.emit(Event{
					Kind:       EventToolUpdate,
					TurnID:     turnID,
					ToolCallID: call.ToolCallID,
					ToolName:   call.ToolName,
					ToolKind:   t.Kind(),
					MCPServer:  mcpSrv,
					RawInput:   call.Input,
					Status:     "in_progress",
					TermTail:   tail,
				})
			},
			OnPlanUpdate: func(entries []acp.PlanEntry) {
				s.emit(Event{Kind: EventPlanUpdate, TurnID: turnID, Plan: entries})
			},
			RecordBeforeWrite: s.recordBeforeWrite,
			BuildRepoMap: func(c context.Context, focus []string, maxTok int) (string, error) {
				return BuildRepoMap(c, s.host, focus, maxTok)
			},
			SpawnSubagent: func(c context.Context, req tools.SubagentRequest) (string, error) {
				return s.runSubagentWithConfig(c, mode, cfgSnap, req)
			},
			LoadSkill: func(c context.Context, name string) (string, error) {
				loaded, err := s.LoadSkillBodyForModel(c, name)
				if err != nil {
					return "", err
				}
				return skills.FormatLoadedSkill(loaded), nil
			},
			ReadMCPResource: func(c context.Context, serverID, uri string) (string, string, error) {
				return s.ReadMCPResource(c, serverID, uri)
			},
		}

		outputs[i] = s.runToolGated(ctx, t, call, ec, func() {
			s.emit(Event{
				Kind:       EventToolUpdate,
				TurnID:     turnID,
				ToolCallID: call.ToolCallID,
				ToolName:   call.ToolName,
				ToolKind:   t.Kind(),
				MCPServer:  mcpSrv,
				RawInput:   call.Input,
				Title:      call.ToolName,
				Status:     "in_progress",
			})
		})
	}

	// Execute contiguous read-only / low-risk command runs concurrently (up to 8
	// goroutines) while keeping mutating tool calls strictly serial for
	// deterministic checkpoints & diffs.
	runParallelSafeBatches(ctx, len(calls), func(idx int) bool {
		errMsg := ""
		if idx < len(argErrs) {
			errMsg = argErrs[idx]
		}
		return isParallelSafeToolCall(s.registry, calls[idx], errMsg)
	}, func(idx int) {
		if ctx.Err() != nil {
			outputs[idx] = tools.ToolOutput{IsError: true, Text: "cancelled"}
			return
		}
		runOne(idx, calls[idx])
	})

	parts = make([]llm.ContentPart, 0, len(calls))
	for i, call := range calls {
		out := outputs[i]
		status := "completed"
		if out.IsError {
			status = "failed"
		}
		title := out.Title
		if title == "" {
			title = call.ToolName
		}
		tKind := "other"
		mcpSrv := ""
		if t, ok := s.registry.Get(call.ToolName); ok {
			tKind = t.Kind()
			if ma, ok := t.(tools.MCPToolAdapter); ok {
				mcpSrv = ma.Desc.ServerID
			}
		}
		if mcpSrv == "" && out.Metadata != nil {
			if srv, ok := out.Metadata["mcpServer"].(string); ok {
				mcpSrv = srv
			}
		}
		if len(out.Diffs) > 0 && !out.IsError {
			edited = true
		}
		if !skipped[i] && (call.ToolName == "run_command" || call.ToolName == "code_intel") {
			verified = true
		}

		if !skipped[i] {
			t, ok := s.registry.Get(call.ToolName)
			readOnly := ok && t.ReadOnly()
			nudge, halt := doom.ObserveCall(call.ToolName, call.Input, readOnly, len(out.Diffs) > 0, out.IsError, out.Text)
			if halt {
				doomHalt = true
				doomNotice = nudge
			}
			if nudge != "" {
				out.Text += "\n\n" + nudge
			}
		}

		s.emit(Event{
			Kind:       EventToolDone,
			TurnID:     turnID,
			ToolCallID: call.ToolCallID,
			ToolName:   call.ToolName,
			ToolKind:   tKind,
			MCPServer:  mcpSrv,
			RawInput:   call.Input,
			DurationMs: durations[i].Milliseconds(),
			SpillPath:  out.SpillPath,
			Title:      title,
			Status:     status,
			Locations:  out.Locations,
			Diffs:      out.Diffs,
			TermTail:   out.TermTail,
			Text:       out.Text,
			IsError:    out.IsError,
		})

		parts = append(parts, llm.ContentPart{
			Type:       "tool_result",
			ToolCallID: call.ToolCallID,
			ToolName:   call.ToolName,
			Text:       out.Text,
			IsError:    out.IsError,
		})
	}
	return parts, doomHalt, doomNotice, edited, verified
}

// isParallelSafeToolCall reports whether call can safely execute concurrently
// with adjacent read-only calls in the same LLM turn. In addition to tools
// declaring ReadOnly()==true, low-risk read-only run_command invocations (which
// never mutate files or trigger interactive permission prompts) are eligible.
func isParallelSafeToolCall(reg *tools.Registry, call llm.ContentPart, argErr string) bool {
	if argErr != "" {
		return true
	}
	t, ok := reg.Get(call.ToolName)
	if !ok {
		return false
	}
	if t.ReadOnly() {
		return true
	}
	if call.ToolName == "run_command" {
		var in struct {
			Command string `json:"command"`
		}
		if json.Unmarshal(call.Input, &in) == nil && strings.TrimSpace(in.Command) != "" {
			risk, _ := tools.ClassifyCommandRisk(in.Command)
			return risk == tools.RiskLow
		}
	}
	return false
}

// runParallelSafeBatches runs contiguous spans where isParallel(i) is true
// concurrently (bounded to 8 workers) while executing all other items serially.
func runParallelSafeBatches(ctx context.Context, n int, isParallel func(int) bool, runOne func(int)) {
	for i := 0; i < n; {
		if ctx.Err() != nil {
			runOne(i)
			i++
			continue
		}
		if !isParallel(i) {
			runOne(i)
			i++
			continue
		}
		j := i + 1
		for j < n && isParallel(j) {
			j++
		}
		if j-i == 1 {
			runOne(i)
		} else {
			sem := make(chan struct{}, 8)
			var wg sync.WaitGroup
			for k := i; k < j; k++ {
				wg.Add(1)
				go func(idx int) {
					defer wg.Done()
					sem <- struct{}{}
					defer func() { <-sem }()
					runOne(idx)
				}(k)
			}
			wg.Wait()
		}
		i = j
	}
}

// Bounded retry policy for truncated / transiently failed model streams.
const maxStreamRetries = 2

var streamRetryBackoff = 500 * time.Millisecond

func isRetryableStreamError(err error) bool {
	if err == nil || errors.Is(err, llm.ErrContextOverflow) {
		return false
	}
	if errors.Is(err, llm.ErrStreamTruncated) {
		return true
	}
	var apiErr *llm.APIError
	return errors.As(err, &apiErr) && apiErr.Retryable()
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// thinkingBlockPart returns a verbatim copy of a completed reasoning block.
func thinkingBlockPart(ev llm.StreamEvent) *llm.ContentPart {
	if ev.Block == nil {
		return nil
	}
	b := *ev.Block
	switch b.Type {
	case "thinking":
		if b.Text == "" && b.Signature == "" {
			return nil
		}
	case "redacted_thinking":
		if b.Data == "" {
			return nil
		}
	default:
		return nil
	}
	return &b
}

// toolUsePart converts EventToolCallDone into a tool_use part, preserving the
// provider signature (Gemini thoughtSignature must round-trip on this part).
func toolUsePart(ev llm.StreamEvent) llm.ContentPart {
	return llm.ContentPart{
		Type:       "tool_use",
		ToolCallID: ev.ToolCallID,
		ToolName:   ev.ToolName,
		Input:      ev.Args,
		Signature:  ev.Signature,
	}
}

func invalidArgsReason(ev llm.StreamEvent) string {
	if !ev.ArgsInvalid {
		return ""
	}
	if strings.TrimSpace(ev.ArgsError) != "" {
		return ev.ArgsError
	}
	return "tool call arguments are not a valid JSON object"
}

func invalidArgsOutput(toolName, reason string) tools.ToolOutput {
	return tools.ToolOutput{
		IsError: true,
		Title:   toolName + " (invalid arguments)",
		Text: fmt.Sprintf("Tool %q was NOT executed: %s. Resend the call with arguments as a single valid JSON object matching the tool's input schema.",
			toolName, reason),
	}
}

func (s *Session) recordBeforeWrite(c context.Context, absPath string) error {
	return s.cps().RecordBeforeWrite(c, s.host, absPath)
}

// runToolGated executes one tool call through the shared deterministic gate
// used by both the main loop and subagents: PreToolUse hooks (deny / ask with
// host permission), execution, then PostEdit / PostToolUse hook feedback.
func (s *Session) runToolGated(ctx context.Context, t tools.Tool, call llm.ContentPart, ec *tools.ExecContext, onStart func()) tools.ToolOutput {
	var rawMap map[string]any
	_ = json.Unmarshal(call.Input, &rawMap)
	dec := s.hooks.RunEvent(ctx, "PreToolUse", call.ToolName, rawMap)
	switch dec.Decision {
	case "allow":
	case "ask":
		if !ec.BypassPermissions && !s.confirmHookAsk(ctx, t, call, dec) {
			reason := dec.Reason
			if reason == "" {
				reason = "approval requested by hook was not granted"
			}
			return tools.ToolOutput{
				IsError: true,
				Title:   call.ToolName + " (not approved)",
				Text:    "Blocked by PreToolUse hook (approval denied): " + reason,
			}
		}
	default: // "deny" and anything unexpected fail closed
		return tools.ToolOutput{
			IsError: true,
			Title:   call.ToolName + " (blocked by hook)",
			Text:    "Blocked by PreToolUse hook: " + dec.Reason,
		}
	}

	if onStart != nil {
		onStart()
	}
	out := t.Execute(ctx, ec, call.Input)

	// PostEdit & PostToolUse hooks append deterministic feedback back into observation.
	if !out.IsError && len(out.Diffs) > 0 {
		if pd := s.hooks.RunEvent(ctx, "PostEdit", call.ToolName, map[string]any{"path": out.Diffs[0].Path}); pd.Feedback != "" {
			out.Text += "\n\n[PostEdit Hook]\n" + pd.Feedback
		}
	}
	if pd := s.hooks.RunEvent(ctx, "PostToolUse", call.ToolName, map[string]any{"isError": out.IsError, "title": out.Title}); pd.Feedback != "" {
		out.Text += "\n\n[PostToolUse Hook]\n" + pd.Feedback
	}
	return out
}

// confirmHookAsk asks the host/user to approve a tool call that a PreToolUse
// hook flagged with decision "ask". Only an explicit allow_once selection passes.
func (s *Session) confirmHookAsk(ctx context.Context, t tools.Tool, call llm.ContentPart, dec HookDecision) bool {
	rawIn, _ := json.Marshal(map[string]any{
		"hook":   "PreToolUse",
		"tool":   call.ToolName,
		"reason": dec.Reason,
		"input":  json.RawMessage(nonEmptyJSON(call.Input)),
	})
	title := fmt.Sprintf("Hook requests approval for %s", call.ToolName)
	if dec.Reason != "" {
		title += ": " + dec.Reason
	}
	res, err := s.host.RequestPermission(ctx, acp.RequestPermissionParams{
		ToolCall: acp.ToolCallSummary{
			ToolCallID: call.ToolCallID,
			Title:      title,
			Kind:       t.Kind(),
			RawInput:   rawIn,
		},
		Options: []acp.PermissionOption{
			{OptionID: "allow_once", Name: "Allow once", Kind: acp.PermissionAllowOnce},
			{OptionID: "reject_once", Name: "Reject", Kind: acp.PermissionRejectOnce},
		},
	})
	return err == nil && res.Outcome.Outcome == acp.OutcomeSelected && res.Outcome.OptionID == "allow_once"
}

func nonEmptyJSON(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 || !json.Valid(raw) {
		return json.RawMessage("null")
	}
	return raw
}

// Compact executes tail-preserving structured context compaction via LLM and
// appends a NodeCompaction record to the session tree (original history stays intact).
func (s *Session) Compact(ctx context.Context) (string, error) {
	return s.compactInternal(ctx, "", false, false)
}

// CompactWithFocus compacts conversation context with optional focus instructions.
func (s *Session) CompactWithFocus(ctx context.Context, focus string) (string, error) {
	return s.compactInternal(ctx, focus, false, false)
}

// effectiveBudgets derives the effective usable input budget and the matching
// per-request MaxOutputTokens from the same clamped output cap so AutoCompact
// headroom and actual provider requests never diverge (even when MaxOutputTokens
// exceeds a quarter of the context window).
func effectiveBudgets(mi llm.ModelInfo) (inputBudget int, maxOutput int) {
	win := mi.ContextWindow
	if win <= 0 {
		win = 200000
	}
	if mi.MaxOutputTokens > 0 {
		maxOutput = mi.MaxOutputTokens
		if capOut := max(256, win/2); maxOutput > capOut {
			maxOutput = capOut
		}
	} else {
		maxOutput = 16384
		if capOut := max(256, win/4); maxOutput > capOut {
			maxOutput = capOut
		}
	}
	if maxOutput >= win {
		maxOutput = max(1, win/2)
	}
	inputBudget = max(1, win-maxOutput)
	return inputBudget, maxOutput
}

func effectiveInputBudget(mi llm.ModelInfo) int {
	inBudget, _ := effectiveBudgets(mi)
	return inBudget
}

func formatTokenCount(n int) string {
	if n >= 1_000_000 {
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	}
	if n >= 1000 {
		return fmt.Sprintf("%.1fk", float64(n)/1000)
	}
	return strconv.Itoa(n)
}

func (s *Session) compactInternal(ctx context.Context, focus string, allowFallback bool, forceFull bool) (string, error) {
	s.mu.Lock()
	provider := s.provider
	model := s.model
	modelInfo := s.modelInfo
	s.mu.Unlock()
	if provider == nil || model == "" {
		return "", errors.New("cannot compact without a configured LLM provider")
	}
	store := s.Store()
	msgs := store.ActiveMessages()
	if len(msgs) < 2 {
		return "Conversation is already concise; nothing to compact.", nil
	}

	beforeEst := 0
	for _, m := range msgs {
		beforeEst += estimateSingleMessageTokens(m)
	}

	effBudget, effMaxOut := effectiveBudgets(modelInfo)
	tailBudget := min(effBudget/5, 24000)
	if forceFull {
		tailBudget = 0
	}
	splitIdx := SelectCompactionSplit(msgs, tailBudget)
	prefix := msgs[:splitIdx]
	tail := msgs[splitIdx:]

	rawTranscript := BuildCompactionTranscript(prefix, 64*1024)
	sysPrompt := compactionSystemPrompt
	if focus = strings.TrimSpace(focus); focus != "" {
		sysPrompt += "\n\nAdditional user focus to preserve carefully:\n" + focus
	}

	var summary strings.Builder
	u, _, err := provider.Stream(ctx, llm.StreamRequest{
		Model:           model,
		SystemSections:  []llm.SystemSection{{Text: sysPrompt}},
		Messages:        []llm.Message{{Role: llm.RoleUser, Parts: []llm.ContentPart{{Type: "text", Text: rawTranscript}}}},
		MaxOutputTokens: min(4096, effMaxOut),
	}, func(ev llm.StreamEvent) {
		if ev.Kind == llm.EventTextDelta {
			summary.WriteString(ev.Text)
		}
	})
	s.recordUsage(u, 0)
	s.turnCostNano.Add(u.EstimatedCostNano)

	// Never fall back extractively or mutate the session tree if the turn/context was cancelled.
	if ctxErr := ctx.Err(); ctxErr != nil {
		return "", ctxErr
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return "", err
	}

	sumText := strings.TrimSpace(summary.String())
	usedFallback := false
	if err != nil || sumText == "" {
		if !allowFallback {
			if err != nil {
				return "", err
			}
			return "", errors.New("compaction returned empty summary")
		}
		sumText = BuildExtractiveFallbackSummary(prefix, focus)
		usedFallback = true
	}

	if ctxErr := ctx.Err(); ctxErr != nil {
		return "", ctxErr
	}

	clonedTail := make([]llm.Message, len(tail))
	for i, tm := range tail {
		clonedTail[i] = cloneMessage(tm)
	}
	if _, err := store.Append(SessionNode{
		Kind:          NodeCompaction,
		Summary:       sumText,
		PreservedTail: clonedTail,
		Model:         model,
	}); err != nil {
		return "", err
	}

	afterMsgs := store.ActiveMessages()
	afterEst := 0
	for _, m := range afterMsgs {
		afterEst += estimateSingleMessageTokens(m)
	}
	// Reset micro-compaction cutoff & cached repo map (prefix is freshly anchored at compaction).
	s.mu.Lock()
	s.microCompactCutoff = 0
	s.repoMapCache = ""
	s.lastPromptTokens = afterEst
	s.lastPromptMsgCount = len(afterMsgs)
	tot := s.totalUsage
	win := s.modelInfo.ContextWindow
	s.mu.Unlock()

	tCopy := tot
	s.emit(Event{
		Kind:             EventUsageUpdate,
		TotalUsage:       &tCopy,
		LastPromptTokens: afterEst,
		ContextWindow:    win,
	})

	modeTag := ""
	if usedFallback {
		modeTag = " · extractive fallback"
	}
	tailNote := ""
	if len(clonedTail) > 0 {
		tailNote = fmt.Sprintf(", kept %d recent msg(s)", len(clonedTail))
	}
	s.emit(Event{
		Kind:       EventCompacted,
		SystemKind: "compaction",
		Text: fmt.Sprintf("Context compacted (%s → %s tokens%s%s)",
			formatTokenCount(beforeEst), formatTokenCount(afterEst), tailNote, modeTag),
	})
	return sumText, nil
}

// Rewind restores files and session branch state to before checkpointID.
func (s *Session) Rewind(ctx context.Context, checkpointID string) ([]string, error) {
	store := s.Store()
	beforeNodeID, restored, err := s.cps().Rewind(ctx, s.host, checkpointID, s.agentName, store.HasNode)
	if err != nil {
		return restored, err
	}
	if !store.SetLeaf(beforeNodeID) {
		return restored, fmt.Errorf("files restored but conversation node %q for checkpoint %s was not found; conversation left unchanged", beforeNodeID, checkpointID)
	}
	s.emit(Event{
		Kind: EventSystemNotice,
		Text: fmt.Sprintf("Rewound %d file(s) and restored conversation to checkpoint %s", len(restored), checkpointID),
	})
	return restored, nil
}

func (s *Session) handleSlashCommand(ctx context.Context, raw string) (handled bool, rewrite string, stopReason string, err error) {
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		return false, "", "", nil
	}
	rawCmd := fields[0]
	cmd := strings.ToLower(rawCmd)
	arg := strings.TrimSpace(strings.TrimPrefix(raw, rawCmd))

	switch cmd {
	case "/auto", "/code", "/plan", "/bypass", "/ask", "/review":
		mode := strings.TrimPrefix(cmd, "/")
		if err := s.SetMode(mode); err != nil {
			s.emit(Event{Kind: EventSystemNotice, Text: err.Error(), IsError: true})
			return true, "", acp.StopReasonEndTurn, nil
		}
		norm := s.Mode()
		s.emit(Event{Kind: EventSystemNotice, Text: "Switched Native Agent mode to " + norm})
		if arg != "" {
			return false, arg, "", nil
		}
		return true, "", acp.StopReasonEndTurn, nil

	case "/compact":
		sum, err := s.CompactWithFocus(ctx, arg)
		if err != nil {
			s.emit(Event{Kind: EventSystemNotice, Text: "Compact failed: " + err.Error(), IsError: true})
			return true, "", "error", err
		}
		s.emit(Event{Kind: EventTextDelta, Text: "### Compacted Context Summary\n\n" + sum})
		return true, "", acp.StopReasonEndTurn, nil

	case "/context":
		if arg != "" {
			parsed, perr := parseContextTokenArg(arg)
			if perr != nil {
				s.emit(Event{Kind: EventSystemNotice, Text: perr.Error(), IsError: true})
				return true, "", acp.StopReasonEndTurn, nil
			}
			s.SetContextWindow(parsed, 0)
			s.emit(Event{Kind: EventSystemNotice, Text: fmt.Sprintf("Session context window set to %s tokens", formatTokenCount(parsed))})
			return true, "", acp.StopReasonEndTurn, nil
		}
		s.mu.Lock()
		mi := s.modelInfo
		autoOn := s.cfg.EffectiveAutoCompact()
		thr := s.cfg.EffectiveCompactionThreshold()
		lastP := s.lastPromptTokens
		tot := s.totalUsage
		s.mu.Unlock()
		effBudget, effMaxOut := effectiveBudgets(mi)
		pct := 0
		if mi.ContextWindow > 0 {
			pct = min(100, lastP*100/mi.ContextWindow)
		}
		autoLbl := "ON"
		if !autoOn {
			autoLbl = "OFF"
		}
		msg := fmt.Sprintf("Model: %s (%s)\nContext window: %s tokens (usable input budget: %s, max output: %s)\nCurrent prompt: %d%% (%s tokens)\nAuto-Compact: %s (threshold: %.0f%% -> %s tokens)\nKV Cache hit rate: %.0f%%\n\nTip: run `/context 400k` or `/context 1m` to adjust this session's context window.",
			s.Model(), s.ProviderID(),
			formatTokenCount(mi.ContextWindow), formatTokenCount(effBudget), formatTokenCount(effMaxOut),
			pct, formatTokenCount(lastP),
			autoLbl, thr*100, formatTokenCount(int(float64(effBudget)*thr)),
			tot.CacheHitRatio()*100)
		s.emit(Event{Kind: EventTextDelta, Text: msg})
		return true, "", acp.StopReasonEndTurn, nil

	case "/checkpoint", "/checkpoints":
		cps := s.cps().List()
		if len(cps) == 0 {
			s.emit(Event{Kind: EventSystemNotice, Text: "No checkpoints recorded yet in this workspace."})
			return true, "", acp.StopReasonEndTurn, nil
		}
		var sb strings.Builder
		sb.WriteString("### Workspace Checkpoints\n")
		for _, cp := range cps {
			fmt.Fprintf(&sb, "- `%s` · %s · %d file(s) · %s\n", cp.ID, cp.CreatedAt.Local().Format("15:04:05"), len(cp.Files), cp.Label)
		}
		sb.WriteString("\nRun `/rewind <checkpoint-id>` (or `/rewind` for latest) to restore files & conversation.")
		s.emit(Event{Kind: EventTextDelta, Text: sb.String()})
		return true, "", acp.StopReasonEndTurn, nil

	case "/rewind":
		restored, err := s.Rewind(ctx, arg)
		if err != nil {
			s.emit(Event{Kind: EventSystemNotice, Text: "Rewind failed: " + err.Error(), IsError: true})
			return true, "", acp.StopReasonEndTurn, nil
		}
		var sb strings.Builder
		fmt.Fprintf(&sb, "Rewound %d file(s):\n", len(restored))
		for _, p := range restored {
			fmt.Fprintf(&sb, "- `%s`\n", normalizeRelPath(s.host.WorkspaceRoot(), p, s.host.IsRemote()))
		}
		s.emit(Event{Kind: EventTextDelta, Text: sb.String()})
		return true, "", acp.StopReasonEndTurn, nil

	case "/fork":
		forked, err := s.Store().Fork(s.sessionDir, s.workspaceKey, "")
		if err != nil {
			s.emit(Event{Kind: EventSystemNotice, Text: "Fork failed: " + err.Error(), IsError: true})
			return true, "", acp.StopReasonEndTurn, nil
		}
		forkedCPs, err := NewCheckpointStore(s.checkpointDir, s.workspaceKey, forked.SessionID())
		if err != nil {
			s.emit(Event{Kind: EventSystemNotice, Text: "Fork failed: " + err.Error(), IsError: true})
			return true, "", acp.StopReasonEndTurn, nil
		}
		s.mu.Lock()
		s.store = forked
		s.checkpoints = forkedCPs
		s.mu.Unlock()
		s.emit(Event{Kind: EventSystemNotice, Text: "Forked into new session branch " + forked.SessionID()})
		return true, "", acp.StopReasonEndTurn, nil

	case "/cost":
		tot, lastP, win := s.Telemetry()
		pct := 0
		if win > 0 {
			pct = min(100, lastP*100/win)
		}
		msg := fmt.Sprintf("Model: %s (%s)\nContext: %d%% (%d / %d tokens)\nTotal tokens: %d input (%d cache read, %.0f%% hit) + %d output\nEstimated cost: $%.4f",
			s.Model(), s.ProviderID(), pct, lastP, win,
			tot.TotalPromptTokens(), tot.CacheReadTokens, tot.CacheHitRatio()*100, tot.OutputTokens, tot.EstimatedCostUSD())
		s.emit(Event{Kind: EventTextDelta, Text: msg})
		return true, "", acp.StopReasonEndTurn, nil

	case "/skills":
		list := s.Skills(ctx)
		if len(list) == 0 {
			s.emit(Event{Kind: EventSystemNotice, SystemKind: "skill", Text: "No skills discovered (.sunbook/skills, .agents/skills, .claude/skills, or user config/skills)."})
			return true, "", acp.StopReasonEndTurn, nil
		}
		var sb strings.Builder
		sb.WriteString("### Discovered Skills\n")
		for _, sk := range list {
			state := "ON"
			if sk.Disabled {
				state = "OFF"
			}
			fmt.Fprintf(&sb, "- `%s` [%s · %s] — %s\n", sk.ID, sk.ScopeTag(), state, sk.Description)
		}
		sb.WriteString("\nInvoke with `/skill <name> [instructions]` or `/<name> [instructions]`.")
		s.emit(Event{Kind: EventTextDelta, Text: sb.String()})
		return true, "", acp.StopReasonEndTurn, nil

	case "/skill":
		if arg == "" {
			s.emit(Event{Kind: EventSystemNotice, SystemKind: "skill", Text: "Usage: /skill <skill-name> [instructions]"})
			return true, "", acp.StopReasonEndTurn, nil
		}
		parts := strings.Fields(arg)
		skillName := parts[0]
		rest := strings.TrimSpace(strings.TrimPrefix(arg, skillName))
		loaded, err := s.LoadSkillBody(ctx, skillName)
		if err != nil {
			s.emit(Event{Kind: EventSystemNotice, SystemKind: "error", Text: "Skill load failed: " + err.Error(), IsError: true})
			return true, "", acp.StopReasonEndTurn, nil
		}
		s.emit(Event{Kind: EventSystemNotice, SystemKind: "skill", Text: fmt.Sprintf("Skill loaded: %s (%s)", loaded.Skill.ID, loaded.Skill.SourceLabel)})
		if rest == "" {
			rest = fmt.Sprintf("Follow the %s skill instructions for the current workspace context.", loaded.Skill.ID)
		}
		return false, skills.FormatLoadedSkill(loaded) + "\n\n" + rest, "", nil

	case "/mcp":
		snaps := s.MCPStatus()
		if len(snaps) == 0 {
			s.emit(Event{Kind: EventSystemNotice, SystemKind: "mcp", Text: "No MCP servers configured. Open Agent Config → MCP tab or add .sunbook/mcp.json."})
			return true, "", acp.StopReasonEndTurn, nil
		}
		var sb strings.Builder
		sb.WriteString("### MCP Servers\n")
		for _, st := range snaps {
			fmt.Fprintf(&sb, "- `%s` [%s · %s] — %d tool(s), %d resource(s), %d prompt(s)",
				st.ID, st.State, st.Source, len(st.Tools), len(st.Resources), len(st.Prompts))
			if st.LastError != "" {
				fmt.Fprintf(&sb, " · error: %s", st.LastError)
			}
			sb.WriteByte('\n')
		}
		s.emit(Event{Kind: EventTextDelta, Text: sb.String()})
		return true, "", acp.StopReasonEndTurn, nil

	case "/init":
		return false, "Inspect this repository (files, build/test commands, architecture, coding conventions) and draft a concise, high-signal AGENTS.md at the workspace root. Verify all commands exist before writing.", "", nil
	}

	// Support /mcp:<server>:<prompt> [args]: match /mcp: case-insensitively while
	// preserving exact server ID and prompt name casing from the raw command.
	if len(rawCmd) > len("/mcp:") && strings.EqualFold(rawCmd[:len("/mcp:")], "/mcp:") {
		spec := rawCmd[len("/mcp:"):]
		srvID, promptName, ok := strings.Cut(spec, ":")
		if ok && srvID != "" && promptName != "" {
			promptArgs := parseMCPPromptArgs(arg)
			expanded, err := s.GetMCPPrompt(ctx, srvID, promptName, promptArgs)
			if err != nil {
				s.emit(Event{Kind: EventSystemNotice, SystemKind: "error", Text: fmt.Sprintf("MCP prompt %s/%s failed: %v", srvID, promptName, err), IsError: true})
				return true, "", acp.StopReasonEndTurn, nil
			}
			s.emit(Event{Kind: EventSystemNotice, SystemKind: "mcp", Text: fmt.Sprintf("MCP prompt loaded: %s/%s", srvID, promptName)})
			if arg != "" && len(promptArgs) == 0 {
				expanded += "\n\n" + arg
			}
			return false, expanded, "", nil
		}
	}

	// Support direct /<skill-name> [instructions] for enabled user-invocable skills.
	if candidate := strings.TrimPrefix(cmd, "/"); candidate != "" {
		cat := s.ensureSkillsCatalog(ctx)
		if sk, ok := cat.Find(candidate); ok && sk.UserInvocable {
			loaded, err := skills.LoadBody(ctx, s.host.Backend(), sk)
			if err != nil {
				s.emit(Event{Kind: EventSystemNotice, SystemKind: "error", Text: "Skill load failed: " + err.Error(), IsError: true})
				return true, "", acp.StopReasonEndTurn, nil
			}
			s.emit(Event{Kind: EventSystemNotice, SystemKind: "skill", Text: fmt.Sprintf("Skill loaded: %s (%s)", loaded.Skill.ID, loaded.Skill.SourceLabel)})
			rest := arg
			if rest == "" {
				rest = fmt.Sprintf("Follow the %s skill instructions for the current workspace context.", loaded.Skill.ID)
			}
			return false, skills.FormatLoadedSkill(loaded) + "\n\n" + rest, "", nil
		}
	}
	return false, "", "", nil
}

func parseMCPPromptArgs(raw string) map[string]string {
	out := map[string]string{}
	for _, field := range strings.Fields(raw) {
		k, v, ok := strings.Cut(field, "=")
		if ok && k != "" {
			out[k] = strings.Trim(v, `"'`)
		}
	}
	return out
}

func (s *Session) ensureProjectMemory(ctx context.Context) ProjectMemory {
	s.mu.Lock()
	if s.projectMemLoaded {
		pm := s.projectMem
		s.mu.Unlock()
		return pm
	}
	s.mu.Unlock()
	cat := s.ensureSkillsCatalog(ctx)
	pm := LoadProjectMemoryWithSkills(ctx, s.host, cat)
	s.mu.Lock()
	s.projectMem = pm
	s.projectMemLoaded = true
	s.mu.Unlock()
	return pm
}

func parseContextTokenArg(raw string) (int, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	mult := 1
	switch {
	case strings.HasSuffix(s, "m"):
		mult = 1_000_000
		s = strings.TrimSuffix(s, "m")
	case strings.HasSuffix(s, "k"):
		mult = 1_000
		s = strings.TrimSuffix(s, "k")
	}
	val, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || val <= 0 {
		return 0, fmt.Errorf("invalid context size %q (examples: 128k, 200k, 400k, 1m)", raw)
	}
	tokens := int(val * float64(mult))
	if tokens < 8192 || tokens > 2000000 {
		return 0, fmt.Errorf("context window %d out of range (must be between 8192 and 2000000)", tokens)
	}
	return tokens, nil
}

func (s *Session) ensureRepoMap(ctx context.Context) string {
	s.mu.Lock()
	if s.repoMapCache != "" {
		rm := s.repoMapCache
		s.mu.Unlock()
		return rm
	}
	s.mu.Unlock()
	rm, err := BuildRepoMap(ctx, s.host, nil, 2200)
	if err != nil {
		return ""
	}
	s.mu.Lock()
	if s.repoMapCache == "" {
		s.repoMapCache = rm
		s.repoMapAt = time.Now()
	} else {
		rm = s.repoMapCache
	}
	s.mu.Unlock()
	return rm
}

func (s *Session) countWorkspaceErrors(ctx context.Context) int {
	diags, err := s.host.ActiveDiagnostics(ctx, "")
	if err != nil {
		return 0
	}
	n := 0
	for _, d := range diags {
		if d.Severity == "error" {
			n++
		}
	}
	return n
}

func (s *Session) recordUsage(delta llm.Usage, promptTokens int) {
	s.recordUsageWithCount(delta, promptTokens, -1)
}

func (s *Session) recordUsageWithCount(delta llm.Usage, promptTokens int, msgCount int) {
	s.mu.Lock()
	s.totalUsage.Add(delta)
	if promptTokens > 0 {
		s.lastPromptTokens = promptTokens
		if msgCount >= 0 {
			s.lastPromptMsgCount = msgCount
		}
	}
	tot := s.totalUsage
	lastP := s.lastPromptTokens
	win := s.modelInfo.ContextWindow
	s.mu.Unlock()

	dCopy := delta
	tCopy := tot
	s.emit(Event{
		Kind:             EventUsageUpdate,
		Usage:            &dCopy,
		TotalUsage:       &tCopy,
		LastPromptTokens: lastP,
		ContextWindow:    win,
	})
}

// emit delivers ev to the OnEvent callback. Calls are serialized because
// read-only tool batches execute concurrently; callbacks must not call back
// into methods of this Session that emit (that would self-deadlock).
func (s *Session) emit(ev Event) {
	if s.onEvent == nil {
		return
	}
	s.emitMu.Lock()
	defer s.emitMu.Unlock()
	s.onEvent(ev)
}

func mapStopReason(r string) string {
	switch r {
	case "max_tokens":
		return acp.StopReasonMaxTokens
	case "cancelled":
		return acp.StopReasonCancelled
	case "refusal":
		return acp.StopReasonRefusal
	default:
		return acp.StopReasonEndTurn
	}
}

func summarizeLabel(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	if len(line) > 64 {
		return line[:64] + "…"
	}
	return line
}
