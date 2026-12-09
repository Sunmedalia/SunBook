package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"sunbook/internal/config"
	"sunbook/internal/workspace"
)

const (
	MCPStateDisabled     = "disabled"
	MCPStateDisconnected = "disconnected"
	MCPStateConnecting   = "connecting"
	MCPStateConnected    = "connected"
	MCPStateError        = "error"
)

// MCPServerStatus captures the live connection state and capabilities of one MCP server.
type MCPServerStatus struct {
	ID                   string
	Source               string // "global" | "workspace:.sunbook/mcp.json" | "workspace:.mcp.json"
	BindingScope         string // canonical workspace identity for workspace-declared servers
	Config               config.MCPServerConfig
	State                string
	ServerName           string
	ServerVersion        string
	Capabilities         MCPServerCapabilities
	Tools                []MCPToolDescriptor
	Resources            []MCPResourceDescriptor
	Prompts              []MCPPromptDescriptor
	LastError            string
	StderrTail           string
	SecretRebindRequired bool
	ConnectedAt          time.Time
}

// DiscoveredEntry returns the canonical DiscoveredMCPServer corresponding to s for credential binding.
func (s MCPServerStatus) DiscoveredEntry() config.DiscoveredMCPServer {
	return config.DiscoveredMCPServer{
		ID:           s.ID,
		Source:       s.Source,
		BindingScope: s.BindingScope,
		Config:       s.Config,
	}
}

// MCPTestResult reports the outcome of a standalone MCP server smoke test.
type MCPTestResult struct {
	ServerID     string
	ServerInfo   MCPServerInfo
	Capabilities MCPServerCapabilities
	Tools        []MCPToolDescriptor
	Resources    []MCPResourceDescriptor
	Prompts      []MCPPromptDescriptor
	StderrTail   string
	Elapsed      time.Duration
	Err          error
}

type managedMCPServer struct {
	entry                config.DiscoveredMCPServer
	secrets              map[string]string
	secretRebindRequired bool
	fingerprint          string
	attemptGen           uint64
	cancel               context.CancelFunc
	client               *MCPClient
	status               MCPServerStatus
}

// MCPManager manages the lifecycle, dynamic tool registration, resources, and prompts
// of all configured global and trusted-workspace MCP servers for one session.
type MCPManager struct {
	mu             sync.Mutex
	notifyMu       sync.Mutex // serializes onChange notifications so newer snapshots are never overtaken
	genSeq         uint64
	appliedRev     uint64
	closed         bool
	registry       *Registry
	secretEnvNames []string
	httpTransport  http.RoundTripper
	onChange       func([]MCPServerStatus)
	servers        map[string]*managedMCPServer
}

// SetHTTPTransport overrides the HTTP RoundTripper used for Streamable HTTP MCP servers (primarily for tests).
func (m *MCPManager) SetHTTPTransport(rt http.RoundTripper) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.httpTransport = rt
	m.mu.Unlock()
}

func (m *MCPManager) nextGenLocked() uint64 {
	m.genSeq++
	return m.genSeq
}

func canonicalWorkspaceMCPScope(backend workspace.Backend, root string, isRemote bool) string {
	root = strings.TrimSpace(root)
	if root == "" {
		return ""
	}
	if backend != nil {
		if k := strings.TrimSpace(backend.TrustKey(root)); k != "" {
			return k
		}
	}
	if isRemote {
		return "remote:" + strings.TrimRight(root, "/")
	}
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	root = filepath.Clean(root)
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = filepath.Clean(real)
	}
	return root
}

// NewMCPManager creates an MCPManager bound to reg.
func NewMCPManager(reg *Registry, secretEnvNames []string, onChange func([]MCPServerStatus)) *MCPManager {
	return &MCPManager{
		registry:       reg,
		secretEnvNames: append([]string(nil), secretEnvNames...),
		onChange:       onChange,
		servers:        make(map[string]*managedMCPServer),
	}
}

// DiscoverWorkspaceMCP reads project-level .mcp.json and .sunbook/mcp.json (in order,
// with .sunbook/mcp.json taking precedence). Callers must ONLY invoke this for trusted workspaces.
func DiscoverWorkspaceMCP(ctx context.Context, backend workspace.Backend, root string, isRemote bool) []config.DiscoveredMCPServer {
	if strings.TrimSpace(root) == "" {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	readRel := func(rel string) ([]byte, bool) {
		var abs string
		if isRemote {
			abs = strings.TrimRight(root, "/") + "/" + strings.TrimLeft(rel, "/")
		} else {
			abs = filepath.Join(root, filepath.FromSlash(rel))
		}
		if backend != nil {
			prev, err := backend.ReadPreview(ctx, abs, 128*1024)
			if err != nil || len(prev.Data) == 0 {
				return nil, false
			}
			return prev.Data, true
		}
		data, err := os.ReadFile(abs)
		if err != nil || len(data) == 0 {
			return nil, false
		}
		return data, true
	}

	scope := canonicalWorkspaceMCPScope(backend, root, isRemote)
	var batches [][]config.DiscoveredMCPServer
	for _, rel := range []string{".mcp.json", ".sunbook/mcp.json"} {
		data, ok := readRel(rel)
		if !ok {
			continue
		}
		source := "workspace:" + rel
		parsed, err := config.ParseMCPConfigFile(data, source)
		if err != nil {
			batches = append(batches, []config.DiscoveredMCPServer{{
				ID:           rel,
				Source:       source,
				BindingScope: scope,
				Error:        err.Error(),
			}})
			continue
		}
		if len(parsed) > 0 {
			for i := range parsed {
				parsed[i].BindingScope = scope
			}
			batches = append(batches, parsed)
		}
	}
	if len(batches) == 0 {
		return nil
	}
	return config.MergeMCPServers(nil, batches...)
}

type mcpConnectTask struct {
	id  string
	gen uint64
}

// Reconcile synchronizes live MCP connections with targetEntries.
// Unchanged healthy connections are kept alive; removed/disabled/changed servers
// are cleanly disconnected and their tools unregistered before reconnecting.
// Credentials are resolved strictly by (server ID, config source, workspace scope,
// connection target) binding so overrides or target changes never inherit prior secrets.
func (m *MCPManager) Reconcile(ctx context.Context, targetEntries []config.DiscoveredMCPServer, mcpSecrets map[string]config.BoundMCPSecret) []string {
	notes, _ := m.ReconcileWithRevision(ctx, 0, targetEntries, mcpSecrets)
	return notes
}

// ReconcileWithRevision synchronizes live MCP connections with targetEntries only if
// the manager is still open, ctx is not cancelled, and rev is at least the highest
// revision already applied (when rev > 0). Returns (notes, applied).
func (m *MCPManager) ReconcileWithRevision(ctx context.Context, rev uint64, targetEntries []config.DiscoveredMCPServer, mcpSecrets map[string]config.BoundMCPSecret) ([]string, bool) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return nil, false
	}
	targetByID := make(map[string]config.DiscoveredMCPServer, len(targetEntries))
	for _, e := range targetEntries {
		targetByID[e.ID] = e
	}

	var (
		toClose   []*MCPClient
		toCancel  []context.CancelFunc
		toConnect []mcpConnectTask
		notes     []string
	)

	m.mu.Lock()
	if m.closed || ctx.Err() != nil {
		m.mu.Unlock()
		return nil, false
	}
	if rev > 0 && rev < m.appliedRev {
		m.mu.Unlock()
		return nil, false
	}
	if rev > m.appliedRev {
		m.appliedRev = rev
	}
	if len(m.servers) == 0 && len(targetEntries) == 0 {
		m.mu.Unlock()
		return nil, true
	}
	// 1. Remove servers no longer in targetEntries.
	for id, srv := range m.servers {
		if _, ok := targetByID[id]; !ok {
			if srv.cancel != nil {
				toCancel = append(toCancel, srv.cancel)
				srv.cancel = nil
			}
			srv.attemptGen = m.nextGenLocked()
			if srv.client != nil {
				toClose = append(toClose, srv.client)
				srv.client = nil
			}
			m.unregisterServerToolsLocked(id)
			delete(m.servers, id)
		}
	}

	// 2. Reconcile existing & new entries.
	for _, rawEntry := range targetEntries {
		entry := rawEntry
		entry.Source = entry.EffectiveSource()
		entry.BindingScope = entry.EffectiveBindingScope()
		entry.Config = config.CloneMCPServerConfig(rawEntry.Config)

		secrets, rebindRequired := config.ResolveBoundMCPSecrets(entry, mcpSecrets)
		fp := mcpEntryFingerprint(entry, secrets)
		existing := m.servers[entry.ID]

		if entry.Error != "" {
			if existing != nil {
				if existing.cancel != nil {
					toCancel = append(toCancel, existing.cancel)
					existing.cancel = nil
				}
				if existing.client != nil {
					toClose = append(toClose, existing.client)
					m.unregisterServerToolsLocked(entry.ID)
				}
			}
			gen := m.nextGenLocked()
			m.servers[entry.ID] = &managedMCPServer{
				entry:                entry,
				secrets:              secrets,
				secretRebindRequired: rebindRequired,
				fingerprint:          fp,
				attemptGen:           gen,
				status: MCPServerStatus{
					ID:                   entry.ID,
					Source:               entry.Source,
					BindingScope:         entry.BindingScope,
					Config:               config.CloneMCPServerConfig(entry.Config),
					State:                MCPStateError,
					LastError:            entry.Error,
					SecretRebindRequired: rebindRequired,
				},
			}
			notes = append(notes, fmt.Sprintf("MCP %s config error: %s", entry.ID, entry.Error))
			continue
		}

		if entry.Config.Disabled {
			if existing != nil {
				if existing.cancel != nil {
					toCancel = append(toCancel, existing.cancel)
					existing.cancel = nil
				}
				if existing.client != nil {
					toClose = append(toClose, existing.client)
					m.unregisterServerToolsLocked(entry.ID)
				}
			}
			gen := m.nextGenLocked()
			m.servers[entry.ID] = &managedMCPServer{
				entry:                entry,
				secrets:              secrets,
				secretRebindRequired: rebindRequired,
				fingerprint:          fp,
				attemptGen:           gen,
				status: MCPServerStatus{
					ID:                   entry.ID,
					Source:               entry.Source,
					BindingScope:         entry.BindingScope,
					Config:               config.CloneMCPServerConfig(entry.Config),
					State:                MCPStateDisabled,
					SecretRebindRequired: rebindRequired,
				},
			}
			continue
		}

		if rebindRequired {
			notes = append(notes, fmt.Sprintf("MCP %s: saved credentials belong to a different source or target and were withheld; re-bind in Agent Config → MCP", entry.ID))
		}

		// Keep healthy unchanged connections intact.
		if existing != nil && existing.fingerprint == fp && existing.client != nil && existing.status.State == MCPStateConnected {
			existing.entry = entry
			existing.secretRebindRequired = rebindRequired
			existing.status.Source = entry.Source
			existing.status.BindingScope = entry.BindingScope
			existing.status.SecretRebindRequired = rebindRequired
			continue
		}

		if existing != nil {
			if existing.cancel != nil {
				toCancel = append(toCancel, existing.cancel)
				existing.cancel = nil
			}
			if existing.client != nil {
				toClose = append(toClose, existing.client)
				m.unregisterServerToolsLocked(entry.ID)
			}
		}
		gen := m.nextGenLocked()
		m.servers[entry.ID] = &managedMCPServer{
			entry:                entry,
			secrets:              secrets,
			secretRebindRequired: rebindRequired,
			fingerprint:          fp,
			attemptGen:           gen,
			status: MCPServerStatus{
				ID:                   entry.ID,
				Source:               entry.Source,
				BindingScope:         entry.BindingScope,
				Config:               config.CloneMCPServerConfig(entry.Config),
				State:                MCPStateConnecting,
				SecretRebindRequired: rebindRequired,
			},
		}
		toConnect = append(toConnect, mcpConnectTask{id: entry.ID, gen: gen})
	}
	m.syncResourceToolLocked()
	m.mu.Unlock()

	for _, cancel := range toCancel {
		cancel()
	}
	for _, cl := range toClose {
		_ = cl.Close()
	}
	m.notifyChanged()

	for _, task := range toConnect {
		if ctx.Err() != nil {
			break
		}
		if note, err := m.connectServer(ctx, task.id, task.gen); err != nil {
			notes = append(notes, fmt.Sprintf("MCP %s unavailable: %v", task.id, err))
		} else if note != "" {
			notes = append(notes, note)
		}
	}
	return notes, true
}

// ReconnectOne disconnects (if connected) and reconnects server id.
func (m *MCPManager) ReconnectOne(ctx context.Context, id string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	m.DisconnectOne(id)
	m.mu.Lock()
	if m.closed || ctx.Err() != nil {
		m.mu.Unlock()
		return "", ErrMCPNotConnected
	}
	srv, ok := m.servers[id]
	if !ok {
		m.mu.Unlock()
		return "", fmt.Errorf("unknown MCP server %q", id)
	}
	if srv.entry.Config.Disabled {
		m.mu.Unlock()
		return "", fmt.Errorf("MCP server %q is disabled", id)
	}
	if srv.cancel != nil {
		prevCancel := srv.cancel
		srv.cancel = nil
		prevCancel()
	}
	gen := m.nextGenLocked()
	srv.attemptGen = gen
	srv.status.State = MCPStateConnecting
	srv.status.LastError = ""
	m.mu.Unlock()
	m.notifyChanged()
	return m.connectServer(ctx, id, gen)
}

// DisconnectOne closes server id, cancels any in-flight handshake, and unregisters its tools.
func (m *MCPManager) DisconnectOne(id string) {
	m.mu.Lock()
	srv := m.servers[id]
	var (
		cl     *MCPClient
		cancel context.CancelFunc
	)
	if srv != nil {
		cancel = srv.cancel
		srv.cancel = nil
		srv.attemptGen = m.nextGenLocked()
		cl = srv.client
		srv.client = nil
		m.unregisterServerToolsLocked(id)
		if srv.entry.Config.Disabled {
			srv.status.State = MCPStateDisabled
		} else {
			srv.status.State = MCPStateDisconnected
		}
		srv.status.LastError = ""
		srv.status.Tools = nil
		srv.status.Resources = nil
		srv.status.Prompts = nil
		if cl != nil {
			srv.status.StderrTail = cl.RecentStderr()
		}
		m.syncResourceToolLocked()
	}
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if cl != nil {
		_ = cl.Close()
	}
	m.notifyChanged()
}

func (m *MCPManager) connectServer(ctx context.Context, id string, expectedGen uint64) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	m.mu.Lock()
	srv, ok := m.servers[id]
	if m.closed || !ok || srv.attemptGen != expectedGen || ctx.Err() != nil {
		m.mu.Unlock()
		return "", nil
	}
	attemptCtx, cancel := context.WithCancel(ctx)
	if srv.cancel != nil {
		prev := srv.cancel
		prev()
	}
	srv.cancel = cancel
	entry := srv.entry
	entry.Config = config.CloneMCPServerConfig(srv.entry.Config)
	secrets := cloneStringMap(srv.secrets)
	rebindRequired := srv.secretRebindRequired
	secretEnvs := append([]string(nil), m.secretEnvNames...)
	rt := m.httpTransport
	m.mu.Unlock()
	defer cancel()

	client, err := ConnectMCPWithOptions(attemptCtx, id, entry.Config, ConnectMCPOptions{
		Secrets:        secrets,
		SecretEnvNames: secretEnvs,
		HTTPTransport:  rt,
	})
	if err != nil {
		m.mu.Lock()
		cur := m.servers[id]
		if m.closed || cur == nil || cur.attemptGen != expectedGen {
			m.mu.Unlock()
			return "", nil
		}
		cur.cancel = nil
		cur.status.State = MCPStateError
		cur.status.LastError = err.Error()
		m.mu.Unlock()
		m.notifyChanged()
		return "", err
	}

	caps := client.Capabilities()
	info := client.ServerInfo()

	var (
		toolDescs []MCPToolDescriptor
		resDescs  []MCPResourceDescriptor
		prmDescs  []MCPPromptDescriptor
	)
	if list, lerr := client.ListTools(attemptCtx); lerr == nil {
		toolDescs = list
	} else if caps.Tools || (!caps.Resources && !caps.Prompts) {
		stderr := client.RecentStderr()
		_ = client.Close()
		m.mu.Lock()
		cur := m.servers[id]
		if m.closed || cur == nil || cur.attemptGen != expectedGen {
			m.mu.Unlock()
			return "", nil
		}
		cur.cancel = nil
		cur.status.State = MCPStateError
		cur.status.LastError = fmt.Sprintf("tools/list failed: %v", lerr)
		cur.status.StderrTail = stderr
		m.mu.Unlock()
		m.notifyChanged()
		return "", fmt.Errorf("tools/list failed: %w", lerr)
	}
	if caps.Resources {
		if list, rerr := client.ListResources(attemptCtx); rerr == nil {
			resDescs = list
		}
	}
	if caps.Prompts {
		if list, perr := client.ListPrompts(attemptCtx); perr == nil {
			prmDescs = list
		}
	}

	m.mu.Lock()
	cur := m.servers[id]
	if m.closed || cur == nil || cur.attemptGen != expectedGen {
		m.mu.Unlock()
		_ = client.Close()
		return "", nil
	}
	cur.cancel = nil
	if cur.client != nil {
		old := cur.client
		go old.Close()
	}
	cur.client = client
	cur.status = MCPServerStatus{
		ID:                   id,
		Source:               entry.Source,
		BindingScope:         entry.BindingScope,
		Config:               config.CloneMCPServerConfig(entry.Config),
		State:                MCPStateConnected,
		ServerName:           info.Name,
		ServerVersion:        info.Version,
		Capabilities:         caps,
		Tools:                toolDescs,
		Resources:            resDescs,
		Prompts:              prmDescs,
		StderrTail:           client.RecentStderr(),
		SecretRebindRequired: rebindRequired,
		ConnectedAt:          time.Now(),
	}
	m.unregisterServerToolsLocked(id)
	if m.registry != nil {
		for _, d := range toolDescs {
			m.registry.Register(MCPToolAdapter{Client: client, Desc: d})
		}
	}
	m.syncResourceToolLocked()
	m.mu.Unlock()
	m.notifyChanged()

	var capsSummary []string
	capsSummary = append(capsSummary, fmt.Sprintf("%d tool(s)", len(toolDescs)))
	if len(resDescs) > 0 {
		capsSummary = append(capsSummary, fmt.Sprintf("%d resource(s)", len(resDescs)))
	}
	if len(prmDescs) > 0 {
		capsSummary = append(capsSummary, fmt.Sprintf("%d prompt(s)", len(prmDescs)))
	}
	return fmt.Sprintf("MCP %s connected (%s)", id, strings.Join(capsSummary, ", ")), nil
}

func (m *MCPManager) unregisterServerToolsLocked(serverID string) {
	if m.registry == nil {
		return
	}
	m.registry.UnregisterWhere(func(t Tool) bool {
		if adapter, ok := t.(MCPToolAdapter); ok {
			return adapter.Desc.ServerID == serverID
		}
		return false
	})
}

func (m *MCPManager) syncResourceToolLocked() {
	if m.registry == nil {
		return
	}
	hasResources := false
	for _, srv := range m.servers {
		if srv.client != nil && srv.status.State == MCPStateConnected && (srv.status.Capabilities.Resources || len(srv.status.Resources) > 0) {
			hasResources = true
			break
		}
	}
	if hasResources {
		m.registry.Register(MCPReadResourceTool{})
	} else {
		m.registry.Unregister("mcp_read_resource")
	}
}

// Snapshot returns a sorted copy of every managed MCP server status.
func (m *MCPManager) Snapshot() []MCPServerStatus {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]MCPServerStatus, 0, len(m.servers))
	for _, srv := range m.servers {
		st := srv.status
		st.Config = config.CloneMCPServerConfig(st.Config)
		if srv.client != nil {
			if tail := srv.client.RecentStderr(); tail != "" {
				st.StderrTail = tail
			}
		}
		st.Tools = append([]MCPToolDescriptor(nil), st.Tools...)
		st.Resources = append([]MCPResourceDescriptor(nil), st.Resources...)
		st.Prompts = append([]MCPPromptDescriptor(nil), st.Prompts...)
		out = append(out, st)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].ID < out[j].ID
	})
	return out
}

// AllResources returns all resources advertised by currently connected MCP servers.
func (m *MCPManager) AllResources() []MCPResourceDescriptor {
	snaps := m.Snapshot()
	var out []MCPResourceDescriptor
	for _, s := range snaps {
		if s.State == MCPStateConnected {
			out = append(out, s.Resources...)
		}
	}
	return out
}

// AllPrompts returns all prompts advertised by currently connected MCP servers.
func (m *MCPManager) AllPrompts() []MCPPromptDescriptor {
	snaps := m.Snapshot()
	var out []MCPPromptDescriptor
	for _, s := range snaps {
		if s.State == MCPStateConnected {
			out = append(out, s.Prompts...)
		}
	}
	return out
}

// ReadResource reads uri from connected serverID.
func (m *MCPManager) ReadResource(ctx context.Context, serverID, uri string) (string, string, error) {
	m.mu.Lock()
	srv := m.servers[serverID]
	var cl *MCPClient
	if srv != nil {
		cl = srv.client
	}
	m.mu.Unlock()
	if cl == nil {
		return "", "", fmt.Errorf("MCP server %q is not connected", serverID)
	}
	return cl.ReadResource(ctx, uri)
}

// GetPrompt fetches prompt name from connected serverID.
func (m *MCPManager) GetPrompt(ctx context.Context, serverID, name string, args map[string]string) (string, error) {
	m.mu.Lock()
	srv := m.servers[serverID]
	var cl *MCPClient
	if srv != nil {
		cl = srv.client
	}
	m.mu.Unlock()
	if cl == nil {
		return "", fmt.Errorf("MCP server %q is not connected", serverID)
	}
	return cl.GetPrompt(ctx, name, args)
}

// CloseAll permanently closes the manager, closes all managed MCP clients,
// cancels in-flight handshakes, and unregisters their tools so subsequent stale
// reconciles can never repopulate state after shutdown.
func (m *MCPManager) CloseAll() {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.closed = true
	var (
		toClose  []*MCPClient
		toCancel []context.CancelFunc
	)
	for id, srv := range m.servers {
		if srv.cancel != nil {
			toCancel = append(toCancel, srv.cancel)
			srv.cancel = nil
		}
		srv.attemptGen = m.nextGenLocked()
		if srv.client != nil {
			toClose = append(toClose, srv.client)
			srv.client = nil
		}
		m.unregisterServerToolsLocked(id)
	}
	clear(m.servers)
	m.syncResourceToolLocked()
	m.mu.Unlock()
	for _, cancel := range toCancel {
		cancel()
	}
	for _, cl := range toClose {
		_ = cl.Close()
	}
}

func (m *MCPManager) notifyChanged() {
	if m == nil || m.onChange == nil {
		return
	}
	m.notifyMu.Lock()
	defer m.notifyMu.Unlock()
	m.mu.Lock()
	closed := m.closed
	m.mu.Unlock()
	if closed {
		return
	}
	m.onChange(m.Snapshot())
}

// TestMCPServer performs a standalone connect + discovery check without modifying any live session.
func TestMCPServer(ctx context.Context, id string, cfg config.MCPServerConfig, secrets map[string]string, secretEnvNames []string) MCPTestResult {
	return TestMCPServerWithOptions(ctx, id, cfg, ConnectMCPOptions{
		Secrets:        secrets,
		SecretEnvNames: secretEnvNames,
	})
}

// TestMCPServerWithOptions performs a standalone connect + discovery check with explicit ConnectMCPOptions.
func TestMCPServerWithOptions(ctx context.Context, id string, cfg config.MCPServerConfig, opts ConnectMCPOptions) MCPTestResult {
	start := time.Now()
	res := MCPTestResult{ServerID: id}
	if err := config.ValidateMCPServerConfig(id, cfg); err != nil {
		res.Err = err
		res.Elapsed = time.Since(start)
		return res
	}
	cfg.Disabled = false
	cl, err := ConnectMCPWithOptions(ctx, id, cfg, opts)
	if err != nil {
		res.Err = err
		res.Elapsed = time.Since(start)
		return res
	}
	defer cl.Close()
	res.ServerInfo = cl.ServerInfo()
	res.Capabilities = cl.Capabilities()
	if list, lerr := cl.ListTools(ctx); lerr == nil {
		res.Tools = list
	} else if res.Capabilities.Tools || (!res.Capabilities.Resources && !res.Capabilities.Prompts) {
		res.Err = fmt.Errorf("tools/list failed: %w", lerr)
	}
	if res.Capabilities.Resources {
		if list, rerr := cl.ListResources(ctx); rerr == nil {
			res.Resources = list
		}
	}
	if res.Capabilities.Prompts {
		if list, perr := cl.ListPrompts(ctx); perr == nil {
			res.Prompts = list
		}
	}
	res.StderrTail = cl.RecentStderr()
	res.Elapsed = time.Since(start)
	return res
}

// MCPReadResourceTool lets the agent read a resource exposed by a connected MCP server.
type MCPReadResourceTool struct{}

func (MCPReadResourceTool) Name() string   { return "mcp_read_resource" }
func (MCPReadResourceTool) Kind() string   { return "read" }
func (MCPReadResourceTool) ReadOnly() bool { return true }
func (MCPReadResourceTool) Description() string {
	return "Read a resource URI exposed by a connected MCP server."
}
func (MCPReadResourceTool) Schema() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "server": {"type": "string", "description": "Connected MCP server ID"},
    "uri": {"type": "string", "description": "Resource URI advertised by the MCP server"}
  },
  "required": ["server", "uri"],
  "additionalProperties": false
}`)
}

func (MCPReadResourceTool) Execute(ctx context.Context, ec *ExecContext, raw json.RawMessage) ToolOutput {
	var args struct {
		Server string `json:"server"`
		URI    string `json:"uri"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return ToolOutput{IsError: true, Title: "mcp_read_resource", Text: fmt.Sprintf("invalid arguments: %v", err)}
	}
	args.Server = strings.TrimSpace(args.Server)
	args.URI = strings.TrimSpace(args.URI)
	if args.Server == "" || args.URI == "" {
		return ToolOutput{IsError: true, Title: "mcp_read_resource", Text: "both server and uri are required"}
	}
	if ec == nil || ec.ReadMCPResource == nil {
		return ToolOutput{IsError: true, Title: "mcp_read_resource", Text: "MCP resource reader is unavailable"}
	}
	content, mime, err := ec.ReadMCPResource(ctx, args.Server, args.URI)
	if err != nil {
		return ToolOutput{IsError: true, Title: fmt.Sprintf("MCP %s read %s", args.Server, args.URI), Text: err.Error()}
	}
	shaped, spill := ShapeOutput(content, ec.ScratchDir, "mcp-res-"+args.Server, 16*1024)
	header := ""
	if mime != "" {
		header = fmt.Sprintf("[MIME: %s]\n", mime)
	}
	return ToolOutput{
		Title:     fmt.Sprintf("MCP %s: %s", args.Server, args.URI),
		Text:      header + shaped,
		SpillPath: spill,
		Metadata:  map[string]any{"mcpServer": args.Server, "uri": args.URI},
	}
}

func mcpEntryFingerprint(entry config.DiscoveredMCPServer, secrets map[string]string) string {
	b, _ := json.Marshal(entry.Config)
	h := sha256.New()
	_, _ = h.Write([]byte(entry.ID + "\x00" + entry.EffectiveSource() + "\x00" + entry.EffectiveBindingScope() + "\x00" + entry.Error + "\x00"))
	_, _ = h.Write(b)
	if len(secrets) > 0 {
		keys := sortedKeys(secrets)
		for _, k := range keys {
			_, _ = h.Write([]byte("\x00" + k + "=" + secrets[k]))
		}
	}
	return hex.EncodeToString(h.Sum(nil)[:12])
}

func cloneStringMap(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// ErrMCPNotConnected indicates an operation targeted an unconnected MCP server.
var ErrMCPNotConnected = errors.New("mcp server not connected")
