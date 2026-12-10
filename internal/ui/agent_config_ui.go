package ui

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/agent"
	"sunbook/internal/agent/llm"
	"sunbook/internal/agent/skills"
	"sunbook/internal/agent/tools"
	"sunbook/internal/config"
	"sunbook/internal/text"
)

const (
	agentTabProviders = "providers"
	agentTabHarness   = "harness"
	agentTabSkills    = "skills"
	agentTabMCP       = "mcp"
	agentTabACP       = "acp"
)

var agentConfigTabOrder = []struct {
	id    string
	label string
}{
	{agentTabProviders, "Providers"},
	{agentTabHarness, "Harness"},
	{agentTabSkills, "Skills"},
	{agentTabMCP, "MCP"},
	{agentTabACP, "ACP & Hooks"},
}

type agentConfigTabHit struct {
	ID    string
	Label string
	Rect  rect
}

type agentConfigModal struct {
	baseModalContent
	ActiveTab       string
	Tabs            []agentConfigTabHit
	Actions         []agentModalAction
	DetailHits      []agentModalAction
	DetailRect      rect
	DetailTop       int
	DetailLines     int
	DetailCopyText  string
	SkillBodyCache  map[string]skills.LoadedSkill
	SkillErrorCache map[string]string
}

func newAgentConfigModal(tab string) *agentConfigModal {
	if tab == "" {
		tab = agentTabProviders
	}
	return &agentConfigModal{
		baseModalContent: baseModalContent{kind: modalKindAgentConfig},
		ActiveTab:        tab,
		SkillBodyCache:   make(map[string]skills.LoadedSkill),
		SkillErrorCache:  make(map[string]string),
	}
}

func (c *agentConfigModal) ResetFrameGeometry() {
	c.Tabs = nil
	c.Actions = nil
	c.DetailHits = nil
	c.DetailRect = rect{}
}

func (c *agentConfigModal) InputFocused() bool { return false }

func (c *agentConfigModal) Layout(_ *App, m *modal, w, h int) modalLayout {
	if m.Compact || w < agentSplitModalMinWidth {
		return modalLayout{}
	}
	l := computeSplitModalLayout(w, h, 36, 44, 6)
	c.DetailRect = l.RightRect
	return l
}

func (c *agentConfigModal) RenderHeader(a *App, m *modal, box rect, contentY, leftTextW int, border tcell.Style) int {
	c.Tabs = nil
	tabY := contentY - 1
	if tabY < box.Y+box.H-3 {
		x := box.X + 2
		endX := box.X + 2 + leftTextW
		// When split modal is active, allow tabs to span full top bar if needed? Keep inside left pane cleanly!
		for i, t := range agentConfigTabOrder {
			var pill string
			switch {
			case leftTextW >= 54:
				lbl := t.label
				if t.id == agentTabACP {
					lbl = "ACP"
				}
				pill = fmt.Sprintf(" %d:%s ", i+1, lbl)
			case leftTextW >= 36:
				lbl := t.label
				switch t.id {
				case agentTabProviders:
					lbl = "Prov"
				case agentTabHarness:
					lbl = "Harn"
				case agentTabSkills:
					lbl = "Skills"
				case agentTabMCP:
					lbl = "MCP"
				case agentTabACP:
					lbl = "ACP"
				}
				pill = " " + lbl + " "
			default:
				lbl := t.label[:1]
				pill = fmt.Sprintf(" %d:%s ", i+1, lbl)
			}
			pw := text.Width(pill, 4)
			if x+pw > endX {
				break
			}
			st := a.chrome.Background(a.colors.raised).Foreground(a.colors.muted)
			if c.ActiveTab == t.id {
				st = a.selected.Foreground(a.accent.GetForeground()).Bold(true)
				if a.usesTerminalPalette() {
					st = a.accent.Reverse(true).Bold(true)
				}
			}
			tr := rect{x, tabY, pw, 1}
			a.fill(tr, st)
			a.put(x, tabY, pw, pill, st)
			c.Tabs = append(c.Tabs, agentConfigTabHit{ID: t.id, Label: t.label, Rect: tr})
			x += pw + 1
		}
		if box.H >= 14 && contentY < box.Y+box.H-3 {
			a.put(box.X+2, contentY, leftTextW, strings.Repeat("─", max(0, leftTextW)), border)
			contentY++
		}
	}
	_ = m
	return contentY
}

func (c *agentConfigModal) SelectionStyle(a *App, _ *modal, row rect) (tcell.Style, bool) {
	return a.drawFileSelection(row, true), true
}

func (c *agentConfigModal) FormatRowDetail(a *App, _ *modal, it item, _ bool, rowStyle tcell.Style) (string, tcell.Style, bool) {
	st := rowStyle.Foreground(a.colors.muted)
	switch it.BadgeKind {
	case "ready", "active":
		st = rowStyle.Foreground(a.colors.success)
	case "warn", "connecting":
		st = rowStyle.Foreground(a.colors.warning)
	case "error":
		st = rowStyle.Foreground(a.colors.danger)
	case "info":
		st = rowStyle.Foreground(a.colors.info)
	}
	return it.Detail, st, true
}

func (c *agentConfigModal) EmptyText(_ *modal) (string, bool) {
	return "No items in this section", true
}

func (c *agentConfigModal) OnSelectionChanged(_ *App, _ *modal, changed bool) {
	if changed {
		c.DetailTop = 0
	}
}

func (c *agentConfigModal) ScrollSecondary(_ *App, _ *modal, delta int) bool {
	if c.DetailRect.H <= 0 {
		return false
	}
	maxTop := max(0, c.DetailLines-max(1, c.DetailRect.H-6))
	c.DetailTop = max(0, min(maxTop, c.DetailTop+delta))
	return true
}

func (c *agentConfigModal) selectedItemKey(m *modal) string {
	if m == nil || len(m.Visible) == 0 || m.Selected < 0 || m.Selected >= len(m.Visible) {
		return ""
	}
	return m.Visible[m.Selected].Path
}

func (c *agentConfigModal) RenderRightPane(a *App, m *modal, area rect) {
	if area.W <= 6 || area.H <= 4 {
		return
	}
	c.DetailRect = area
	c.Actions = nil
	c.DetailHits = nil
	a.fill(area, a.base)

	key := c.selectedItemKey(m)
	switch c.ActiveTab {
	case agentTabProviders:
		c.renderProviderDetail(a, area, key)
	case agentTabHarness:
		c.renderHarnessDetail(a, area, key)
	case agentTabSkills:
		c.renderSkillDetail(a, area, key)
	case agentTabMCP:
		c.renderMCPDetail(a, area, key)
	case agentTabACP:
		c.renderACPDetail(a, area, key)
	}
}

type configDetailLine struct {
	key         string
	val         string
	style       tcell.Style
	actionID    string
	actionLabel string
}

func (c *agentConfigModal) drawDetailPane(a *App, area rect, title, subtitle string, titleStyle tcell.Style, lines []configDetailLine, actions []agentModalAction) {
	innerW := max(4, area.W-3)
	y := area.Y
	a.put(area.X+1, y, innerW, fitLabel(title, innerW), titleStyle)
	y++
	if subtitle != "" && y < area.Y+area.H-2 {
		a.put(area.X+1, y, innerW, fitLabel(subtitle, innerW), a.muted)
		y++
	}
	if y < area.Y+area.H-2 {
		a.put(area.X+1, y, innerW, strings.Repeat("─", innerW), a.base.Foreground(a.colors.border))
		y++
	}
	actionRowY := area.Y + area.H - 1
	bodyH := max(0, actionRowY-y-1)
	c.DetailLines = len(lines)
	var copyBuf strings.Builder
	if title != "" {
		copyBuf.WriteString(title)
		copyBuf.WriteByte('\n')
	}
	if subtitle != "" {
		copyBuf.WriteString(subtitle)
		copyBuf.WriteByte('\n')
	}
	for _, dl := range lines {
		if dl.key != "" {
			copyBuf.WriteString(dl.key)
			copyBuf.WriteString(": ")
			copyBuf.WriteString(dl.val)
		} else {
			copyBuf.WriteString(dl.val)
		}
		copyBuf.WriteByte('\n')
	}
	c.DetailCopyText = strings.TrimSpace(copyBuf.String())
	maxTop := max(0, len(lines)-max(1, bodyH))
	c.DetailTop = max(0, min(c.DetailTop, maxTop))

	keyW := min(13, max(8, innerW/4))
	valW := max(4, innerW-keyW-1)
	for i := 0; i < bodyH && c.DetailTop+i < len(lines); i++ {
		dl := lines[c.DetailTop+i]
		rowY := y + i
		cue := ""
		cueW := 0
		if dl.actionID != "" {
			if innerW >= 34 && dl.actionLabel != "" {
				cue = " " + dl.actionLabel + " ›"
			} else {
				cue = " ›"
			}
			cueW = text.Width(cue, 4)
		}
		if dl.key != "" {
			a.put(area.X+1, rowY, keyW, fitLabel(dl.key, keyW), a.muted)
			availValW := max(4, valW-cueW)
			a.put(area.X+1+keyW+1, rowY, availValW, fitLabel(dl.val, availValW), dl.style)
		} else {
			availW := max(4, innerW-cueW)
			a.put(area.X+1, rowY, availW, fitLabel(dl.val, availW), dl.style)
		}
		if dl.actionID != "" && cueW > 0 {
			a.put(area.X+1+innerW-cueW, rowY, cueW, cue, a.accent.Background(a.base.GetBackground()))
			c.DetailHits = append(c.DetailHits, agentModalAction{
				ID:    dl.actionID,
				Label: dl.actionLabel,
				Rect:  rect{area.X + 1, rowY, innerW, 1},
			})
		}
	}
	if bodyH > 0 && actionRowY > y {
		a.put(area.X+1, actionRowY-1, innerW, strings.Repeat("─", innerW), a.base.Foreground(a.colors.border))
	}
	x := area.X + 1
	endX := area.X + area.W - 1
	for _, b := range actions {
		bw := text.Width(b.Label, 4) + 2
		if x+bw > endX {
			break
		}
		b.Rect = rect{x, actionRowY, bw, 1}
		a.drawStoreActionButton(b.Rect, b.Label, b.Primary, b.Active, b.Disabled)
		c.Actions = append(c.Actions, b)
		x += bw + 1
	}
}

func (c *agentConfigModal) renderProviderDetail(a *App, area rect, key string) {
	na := a.cfg.NativeAgent
	innerW := max(8, area.W-4)
	if key == "__add_provider__" {
		lines := []configDetailLine{
			{val: "Add any OpenAI-compatible, Anthropic, or Gemini endpoint.", style: a.base},
			{val: "", style: a.base},
			{val: "Examples: OpenRouter, vLLM, LiteLLM, LM Studio, DeepSeek, Azure.", style: a.muted},
			{val: "API keys are stored separately in 0600 .agent-secrets.json.", style: a.muted},
		}
		c.drawDetailPane(a, area, "+ Add Custom LLM Provider", "Saved atomically to config.json", a.accent.Background(a.base.GetBackground()).Bold(true), lines, []agentModalAction{
			{ID: "prov.add", Label: "Add Provider", Primary: true},
		})
		return
	}
	prov, ok := na.Providers[key]
	if !ok {
		return
	}
	activeID, _, activeModel := config.ResolveActiveNativeProvider(na, a.cfg.AgentSecrets)
	isActive := key == activeID
	_, keySrc := config.ResolveProviderAPIKey(key, prov, a.cfg.AgentSecrets)
	keyDesc := "Not set — click to configure"
	keyStyle := a.base.Foreground(a.colors.warning).Bold(true)
	keyCue := "Set"
	needsKey := key != "ollama"
	if keySrc != "" {
		keyDesc = "Configured (" + keySrc + ")"
		keyStyle = a.base.Foreground(a.colors.success)
		keyCue = "Edit"
		needsKey = false
	} else if key == "ollama" {
		keyDesc = "Not required (local loopback)"
		keyStyle = a.base.Foreground(a.colors.info)
		keyCue = "Edit"
		needsKey = false
	}
	modelID := prov.DefaultModel
	if isActive && activeModel != "" {
		modelID = activeModel
	}
	mi := llm.ResolveModelInfoWithOverrides(modelID, prov, na.ContextWindow, na.MaxOutputTokens)
	sshNet := "Off"
	if prov.UseSSHNetwork {
		sshNet = "On (Remote-SSH)"
	}
	statusTxt := "Ready (inactive)"
	statusSt := a.base.Foreground(a.colors.info)
	subTxt := "Provider: " + key + " · click Set Active to use"
	if prov.Disabled {
		statusTxt = "Disabled"
		statusSt = a.base.Foreground(a.colors.danger)
		subTxt = "Provider: " + key + " · disabled"
	} else if needsKey {
		statusTxt = "Setup required (missing API key)"
		statusSt = a.base.Foreground(a.colors.warning).Bold(true)
		subTxt = "Step 1: Set API Key → Step 2: Pick Model"
	} else if isActive {
		statusTxt = "● Active default provider"
		statusSt = a.base.Foreground(a.colors.success).Bold(true)
		subTxt = "Provider: " + key + " · active & ready"
	}
	ctxVal := fmt.Sprintf("%s tokens", formatCompactTokens(mi.ContextWindow))
	if prov.ContextWindow > 0 {
		ctxVal += " [custom]"
	}
	outVal := fmt.Sprintf("%s tokens", formatCompactTokens(mi.MaxOutputTokens))
	if prov.MaxOutputTokens > 0 {
		outVal += " [custom]"
	}
	lines := []configDetailLine{
		{key: "Status", val: statusTxt, style: statusSt},
		{key: "1. API Key", val: keyDesc, style: keyStyle, actionID: "prov.key", actionLabel: keyCue},
		{key: "2. Model", val: nonEmpty(modelID, "not selected"), style: a.base.Bold(true), actionID: "prov.model", actionLabel: "Pick"},
		{key: "3. Base URL", val: prov.BaseURL, style: a.base, actionID: "prov.url", actionLabel: "Edit"},
		{key: "4. Context", val: ctxVal, style: a.base.Foreground(a.colors.info), actionID: "prov.ctx", actionLabel: "Edit"},
		{key: "5. Max Out", val: outVal, style: a.muted, actionID: "prov.maxout", actionLabel: "Edit"},
		{key: "Adapter", val: prov.Kind, style: a.muted},
		{key: "SSH Proxy", val: sshNet, style: a.muted, actionID: "prov.ssh", actionLabel: "Toggle"},
	}
	if prov.APIKeyEnv != "" {
		lines = append(lines, configDetailLine{key: "Env Var", val: prov.APIKeyEnv, style: a.muted})
	}
	lines = append(lines, configDetailLine{val: "", style: a.base})
	for _, wl := range wrapPlainText("Click any row above to edit directly · Keys: k Key · m Model · f Fetch · c Context · u URL · t Test", innerW) {
		lines = append(lines, configDetailLine{val: wl, style: a.muted})
	}
	isBuiltin := isBuiltinNativeProvider(key)
	var actions []agentModalAction
	switch {
	case needsKey:
		actions = []agentModalAction{
			{ID: "prov.key", Label: "Set API Key", Primary: true},
			{ID: "prov.model", Label: "Model"},
			{ID: "prov.test", Label: "Test"},
			{ID: "prov.activate", Label: "Set Active"},
		}
	case isActive:
		actions = []agentModalAction{
			{ID: "prov.open", Label: "Open Chat", Primary: true},
			{ID: "prov.model", Label: "Model"},
			{ID: "prov.key", Label: "API Key"},
			{ID: "prov.test", Label: "Test"},
		}
	default:
		actions = []agentModalAction{
			{ID: "prov.activate", Label: "Set Active", Primary: true},
			{ID: "prov.model", Label: "Model"},
			{ID: "prov.test", Label: "Test"},
			{ID: "prov.open", Label: "Chat"},
		}
	}
	if !isBuiltin {
		actions = append(actions, agentModalAction{ID: "prov.delete", Label: "Del"})
	}
	c.drawDetailPane(a, area, prov.EffectiveName(key), subTxt, a.accent.Background(a.base.GetBackground()).Bold(true), lines, actions)
}

func (c *agentConfigModal) renderHarnessDetail(a *App, area rect, key string) {
	innerW := max(8, area.W-4)
	info := harnessSettingMeta(a, key)
	var lines []configDetailLine
	lines = append(lines,
		configDetailLine{key: "Current", val: info.current, style: a.base.Foreground(a.colors.info).Bold(true), actionID: "harness.apply", actionLabel: "Edit"},
		configDetailLine{key: "Default", val: info.defVal, style: a.muted},
		configDetailLine{key: "Config Key", val: info.configKey, style: a.muted},
		configDetailLine{val: "", style: a.base},
	)
	for _, wl := range wrapPlainText(info.desc, innerW) {
		lines = append(lines, configDetailLine{val: wl, style: a.base})
	}
	if info.note != "" {
		lines = append(lines, configDetailLine{val: "", style: a.base})
		for _, wl := range wrapPlainText(info.note, innerW) {
			lines = append(lines, configDetailLine{val: wl, style: a.muted})
		}
	}
	c.drawDetailPane(a, area, info.title, "Harness & Agent UI Runtime Setting", a.accent.Background(a.base.GetBackground()).Bold(true), lines, []agentModalAction{
		{ID: "harness.apply", Label: "Edit / Toggle", Primary: true},
		{ID: "detail.copy", Label: "Copy"},
		{ID: "prov.open", Label: "Open Agent Panel"},
	})
}

func (c *agentConfigModal) renderSkillDetail(a *App, area rect, key string) {
	innerW := max(8, area.W-4)
	if key == "__new_ws_skill__" || key == "__new_user_skill__" {
		scopeLabel := "Workspace (.sunbook/skills/<slug>/SKILL.md)"
		if key == "__new_user_skill__" {
			scopeLabel = "User Global (<configDir>/skills/<slug>/SKILL.md)"
		}
		lines := []configDetailLine{
			{key: "Location", val: scopeLabel, style: a.base.Foreground(a.colors.info)},
			{val: "", style: a.base},
			{val: "Creates a structured SKILL.md template with YAML frontmatter and opens it in SunBook for editing.", style: a.base},
			{val: "", style: a.base},
			{val: "Skills can be loaded automatically by the agent via load_skill(name) or invoked directly via /skill <name>, /<name>, or @skill:<name>.", style: a.muted},
		}
		c.drawDetailPane(a, area, "+ Create New Skill", scopeLabel, a.accent.Background(a.base.GetBackground()).Bold(true), lines, []agentModalAction{
			{ID: "skill.create", Label: "Create Skill", Primary: true},
		})
		return
	}
	var target *skills.Skill
	for _, sk := range a.agentSkills() {
		if sk.ID == key {
			cp := sk
			target = &cp
			break
		}
	}
	if target == nil {
		lines := []configDetailLine{
			{val: "No skills discovered yet.", style: a.muted},
			{val: "", style: a.base},
			{val: "Searched directories:", style: a.base},
			{val: "  • .sunbook/skills/ (workspace)", style: a.muted},
			{val: "  • .agents/skills/ & .claude/skills/ (workspace compat)", style: a.muted},
			{val: "  • <configDir>/skills/ (user global)", style: a.muted},
			{val: "  • ~/.agents/skills/ & ~/.claude/skills/ (user compat)", style: a.muted},
		}
		c.drawDetailPane(a, area, "Skills Catalog", "Progressive-disclosure instructions", a.accent.Background(a.base.GetBackground()).Bold(true), lines, []agentModalAction{
			{ID: "skill.new_ws", Label: "New Workspace Skill", Primary: true},
			{ID: "skill.reload", Label: "Reload"},
		})
		return
	}

	statusStr := "Enabled"
	statusSt := a.base.Foreground(a.colors.success).Bold(true)
	if target.Disabled {
		statusStr = "Disabled"
		statusSt = a.base.Foreground(a.colors.danger)
	}
	lines := []configDetailLine{
		{key: "Status", val: statusStr, style: statusSt, actionID: "skill.toggle", actionLabel: "Toggle"},
		{key: "Scope", val: target.ScopeTag() + " (" + target.SourceLabel + ")", style: a.base.Foreground(a.colors.info)},
		{key: "Invoke", val: fmt.Sprintf("/%s  or  @skill:%s", target.ID, target.ID), style: a.base.Foreground(a.colors.folder)},
		{key: "File", val: target.FilePath, style: a.muted, actionID: "skill.open", actionLabel: "Open"},
	}
	if len(target.Triggers) > 0 {
		lines = append(lines, configDetailLine{key: "Triggers", val: strings.Join(target.Triggers, ", "), style: a.muted})
	}
	if len(target.Tags) > 0 {
		lines = append(lines, configDetailLine{key: "Tags", val: strings.Join(target.Tags, ", "), style: a.muted})
	}

	loaded, ok := c.SkillBodyCache[target.ID]
	if !ok && c.SkillErrorCache[target.ID] == "" {
		if ls, err := skills.LoadBody(a.ctx, a.workspace(), *target); err == nil {
			c.SkillBodyCache[target.ID] = ls
			loaded = ls
			ok = true
		} else {
			c.SkillErrorCache[target.ID] = err.Error()
		}
	}
	if ok && len(loaded.BundledFiles) > 0 {
		lines = append(lines, configDetailLine{key: "Bundled", val: strings.Join(loaded.BundledFiles, ", "), style: a.muted})
	}
	lines = append(lines, configDetailLine{val: strings.Repeat("─", max(4, innerW)), style: a.base.Foreground(a.colors.border)})
	if errMsg := c.SkillErrorCache[target.ID]; errMsg != "" {
		lines = append(lines, configDetailLine{val: "Read error: " + errMsg, style: a.base.Foreground(a.colors.danger)})
	} else if ok {
		for _, wl := range wrapPlainText(loaded.Body, innerW) {
			lines = append(lines, configDetailLine{val: wl, style: a.base})
			if len(lines) > 120 {
				lines = append(lines, configDetailLine{val: "… (open SKILL.md in editor for full text)", style: a.muted})
				break
			}
		}
	}
	toggleLbl := "Disable"
	if target.Disabled {
		toggleLbl = "Enable"
	}
	c.drawDetailPane(a, area, target.Name, target.Description, a.accent.Background(a.base.GetBackground()).Bold(true), lines, []agentModalAction{
		{ID: "skill.toggle", Label: toggleLbl, Primary: target.Disabled},
		{ID: "skill.pin", Label: "Use in Chat", Disabled: target.Disabled},
		{ID: "skill.open", Label: "Open File"},
		{ID: "detail.copy", Label: "Copy"},
		{ID: "skill.reload", Label: "Reload"},
	})
}

func (c *agentConfigModal) renderMCPDetail(a *App, area rect, key string) {
	innerW := max(8, area.W-4)
	if key == "__add_mcp__" {
		lines := []configDetailLine{
			{val: "Connect external Model Context Protocol (MCP) servers over stdio or Streamable HTTP.", style: a.base},
			{val: "", style: a.base},
			{val: "Supported MCP capabilities:", style: a.base.Bold(true)},
			{val: "  • Tools (tools/list + tools/call, permission-gated)", style: a.muted},
			{val: "  • Resources (resources/list + @mcp: context + mcp_read_resource)", style: a.muted},
			{val: "  • Prompts (prompts/list + /mcp:<server>:<prompt> slash commands)", style: a.muted},
			{val: "", style: a.base},
			{val: "Tip: Trusted workspaces can also declare project servers in .sunbook/mcp.json or .mcp.json.", style: a.muted},
		}
		c.drawDetailPane(a, area, "+ Add MCP Server", "Global config.json + 0600 .agent-secrets.json", a.accent.Background(a.base.GetBackground()).Bold(true), lines, []agentModalAction{
			{ID: "mcp.add", Label: "Add Server", Primary: true},
		})
		return
	}

	var target *tools.MCPServerStatus
	for _, st := range a.agentMCPStatuses() {
		if st.ID == key {
			cp := st
			target = &cp
			break
		}
	}
	if target == nil {
		lines := []configDetailLine{
			{val: "No MCP servers configured yet.", style: a.muted},
			{val: "", style: a.base},
			{val: "Press 'a' or select '+ Add MCP Server' to add a stdio or HTTP MCP server.", style: a.base},
		}
		c.drawDetailPane(a, area, "MCP Servers", "Model Context Protocol Integration", a.accent.Background(a.base.GetBackground()).Bold(true), lines, []agentModalAction{
			{ID: "mcp.add", Label: "Add Server", Primary: true},
		})
		return
	}

	stateSt := a.muted
	switch target.State {
	case tools.MCPStateConnected:
		stateSt = a.base.Foreground(a.colors.success).Bold(true)
	case tools.MCPStateConnecting:
		stateSt = a.base.Foreground(a.colors.warning).Bold(true)
	case tools.MCPStateError:
		stateSt = a.base.Foreground(a.colors.danger).Bold(true)
	}
	stateText := strings.ToUpper(target.State)
	if target.ServerName != "" {
		stateText += " · " + target.ServerName
		if target.ServerVersion != "" {
			stateText += " " + target.ServerVersion
		}
	}
	endpoint := target.Config.URL
	if target.Config.EffectiveTransport() == "stdio" {
		endpoint = strings.TrimSpace(target.Config.Command + " " + strings.Join(target.Config.Args, " "))
	}
	boundSecrets, rebindNeeded := config.ResolveBoundMCPSecrets(target.DiscoveredEntry(), a.cfg.AgentMCPSecrets)
	secretInfo := "none"
	secretStyle := a.muted
	if len(boundSecrets) > 0 {
		secretInfo = fmt.Sprintf("%d bound secret(s) in 0600 sidecar", len(boundSecrets))
	} else if rebindNeeded || target.SecretRebindRequired {
		secretInfo = "re-bind required (source or target changed)"
		secretStyle = a.base.Foreground(a.colors.warning).Bold(true)
	}

	endpointAction := ""
	endpointCue := ""
	if target.Source == "global" {
		endpointAction = "mcp.edit"
		endpointCue = "Edit"
	}
	lines := []configDetailLine{
		{key: "Status", val: stateText, style: stateSt, actionID: "mcp.test", actionLabel: "Test"},
		{key: "Source", val: target.Source, style: a.base.Foreground(a.colors.info)},
		{key: "Transport", val: target.Config.EffectiveTransport(), style: a.base},
		{key: "Endpoint", val: endpoint, style: a.base, actionID: endpointAction, actionLabel: endpointCue},
		{key: "Timeout", val: fmt.Sprintf("%ds", target.Config.EffectiveTimeoutSec()), style: a.muted},
		{key: "Secrets", val: secretInfo, style: secretStyle, actionID: "mcp.secret", actionLabel: "Edit"},
	}
	if target.LastError != "" {
		lines = append(lines, configDetailLine{val: "", style: a.base})
		for _, wl := range wrapPlainText("Error: "+target.LastError, innerW) {
			lines = append(lines, configDetailLine{val: wl, style: a.base.Foreground(a.colors.danger)})
		}
	}
	if len(target.Tools) > 0 {
		lines = append(lines, configDetailLine{val: "", style: a.base}, configDetailLine{val: fmt.Sprintf("Tools (%d):", len(target.Tools)), style: a.accent.Background(a.base.GetBackground()).Bold(true)})
		for _, tl := range target.Tools {
			tag := ""
			if tl.ReadOnlyHint {
				tag = " [RO]"
			} else if tl.DestructiveHint {
				tag = " [!]"
			}
			desc := truncatePlain(tl.Description, max(12, innerW-len(tl.Name)-len(tag)-6))
			lines = append(lines, configDetailLine{val: fmt.Sprintf("  • %s%s — %s", tl.Name, tag, desc), style: a.base})
		}
	}
	if len(target.Resources) > 0 {
		lines = append(lines, configDetailLine{val: "", style: a.base}, configDetailLine{val: fmt.Sprintf("Resources (%d):", len(target.Resources)), style: a.base.Foreground(a.colors.folder).Bold(true)})
		for _, res := range target.Resources {
			lines = append(lines, configDetailLine{val: fmt.Sprintf("  • %s (%s)", res.URI, res.Name), style: a.muted})
		}
	}
	if len(target.Prompts) > 0 {
		lines = append(lines, configDetailLine{val: "", style: a.base}, configDetailLine{val: fmt.Sprintf("Prompts (%d):", len(target.Prompts)), style: a.base.Foreground(a.colors.info).Bold(true)})
		for _, prm := range target.Prompts {
			lines = append(lines, configDetailLine{val: fmt.Sprintf("  • /mcp:%s:%s — %s", target.ID, prm.Name, truncatePlain(prm.Description, 40)), style: a.muted})
		}
	}
	if strings.TrimSpace(target.StderrTail) != "" {
		lines = append(lines, configDetailLine{val: "", style: a.base}, configDetailLine{val: "Recent Stderr:", style: a.base.Foreground(a.colors.warning)})
		for _, sl := range strings.Split(tailLines(target.StderrTail, 5), "\n") {
			lines = append(lines, configDetailLine{val: "  " + sl, style: a.muted})
		}
	}

	isGlobal := target.Source == "global"
	toggleLbl := "Disable"
	if target.Config.Disabled {
		toggleLbl = "Enable"
	}
	actions := []agentModalAction{
		{ID: "mcp.test", Label: "Test/Reconn", Primary: true},
		{ID: "mcp.toggle", Label: toggleLbl, Disabled: !isGlobal},
		{ID: "mcp.edit", Label: "Edit", Disabled: !isGlobal},
		{ID: "mcp.secret", Label: "Secret"},
		{ID: "mcp.logs", Label: "Logs", Disabled: strings.TrimSpace(target.StderrTail) == ""},
	}
	if isGlobal {
		actions = append(actions, agentModalAction{ID: "mcp.remove", Label: "Del"})
	}
	c.drawDetailPane(a, area, "MCP · "+target.ID, fmt.Sprintf("%dT / %dR / %dP · %s", len(target.Tools), len(target.Resources), len(target.Prompts), target.Source), a.accent.Background(a.base.GetBackground()).Bold(true), lines, actions)
}

func (c *agentConfigModal) renderACPDetail(a *App, area rect, key string) {
	innerW := max(8, area.W-4)
	switch {
	case key == "__add_acp__":
		lines := []configDetailLine{
			{val: "Register an external ACP v1 coding agent executable (stdio JSON-RPC).", style: a.base},
			{val: "Examples: claude-agent-acp, gemini --experimental-acp, codex-acp, opencode acp.", style: a.muted},
		}
		c.drawDetailPane(a, area, "+ Add External ACP Agent", "Saved to config.json agents map", a.accent.Background(a.base.GetBackground()).Bold(true), lines, []agentModalAction{
			{ID: "acp.add", Label: "Add ACP Agent", Primary: true},
		})
	case key == "__add_hook__":
		lines := []configDetailLine{
			{val: "Add a deterministic Native Agent lifecycle hook (trusted workspaces only).", style: a.base},
			{val: "Events: PreToolUse, PostToolUse, PostEdit, Stop.", style: a.muted},
		}
		c.drawDetailPane(a, area, "+ Add Lifecycle Hook", "Saved to nativeAgent.hooks", a.accent.Background(a.base.GetBackground()).Bold(true), lines, []agentModalAction{
			{ID: "hook.add", Label: "Add Hook", Primary: true},
		})
	case strings.HasPrefix(key, "acp:"):
		id := strings.TrimPrefix(key, "acp:")
		agents := a.cfg.Agents
		if len(agents) == 0 {
			agents = config.DefaultAgents()
		}
		ag, ok := agents[id]
		if !ok {
			return
		}
		stTxt := "Enabled"
		stStyle := a.base.Foreground(a.colors.success)
		if ag.Disabled {
			stTxt = "Disabled"
			stStyle = a.base.Foreground(a.colors.danger)
		}
		lines := []configDetailLine{
			{key: "Status", val: stTxt, style: stStyle, actionID: "acp.toggle", actionLabel: "Toggle"},
			{key: "Command", val: strings.TrimSpace(ag.Command + " " + strings.Join(ag.Args, " ")), style: a.base, actionID: "acp.edit", actionLabel: "Edit"},
			{key: "Sensitive", val: ag.EffectiveSensitiveFilePolicy(), style: a.muted},
			{key: "Perm Timeout", val: fmt.Sprintf("%ds", ag.EffectivePermissionTimeoutSec()), style: a.muted},
		}
		toggleLbl := "Disable"
		if ag.Disabled {
			toggleLbl = "Enable"
		}
		c.drawDetailPane(a, area, ag.EffectiveName(id), "External ACP Agent ID: "+id, a.accent.Background(a.base.GetBackground()).Bold(true), lines, []agentModalAction{
			{ID: "acp.connect", Label: "Connect", Primary: !ag.Disabled, Disabled: ag.Disabled},
			{ID: "acp.edit", Label: "Edit Cmd"},
			{ID: "acp.toggle", Label: toggleLbl},
			{ID: "acp.logs", Label: "Logs"},
			{ID: "acp.reset_approvals", Label: "Reset Perms"},
		})
	case strings.HasPrefix(key, "hook:"):
		idx, err := strconv.Atoi(strings.TrimPrefix(key, "hook:"))
		if err != nil || idx < 0 || idx >= len(a.cfg.NativeAgent.Hooks) {
			return
		}
		hk := a.cfg.NativeAgent.Hooks[idx]
		stTxt := "Enabled"
		stStyle := a.base.Foreground(a.colors.success)
		if hk.Disabled {
			stTxt = "Disabled"
			stStyle = a.base.Foreground(a.colors.danger)
		}
		matchTool := hk.MatchTool
		if matchTool == "" {
			matchTool = "* (all tools)"
		}
		lines := []configDetailLine{
			{key: "Event", val: hk.Event, style: a.base.Foreground(a.colors.info).Bold(true)},
			{key: "Status", val: stTxt, style: stStyle, actionID: "hook.toggle", actionLabel: "Toggle"},
			{key: "Match Tool", val: matchTool, style: a.base},
			{key: "Command", val: strings.TrimSpace(hk.Command + " " + strings.Join(hk.Args, " ")), style: a.base},
			{key: "Timeout", val: fmt.Sprintf("%ds", hk.EffectiveTimeoutSec()), style: a.muted},
		}
		toggleLbl := "Disable"
		if hk.Disabled {
			toggleLbl = "Enable"
		}
		c.drawDetailPane(a, area, fmt.Sprintf("Hook #%d · %s", idx+1, hk.Event), "Deterministic lifecycle hook", a.accent.Background(a.base.GetBackground()).Bold(true), lines, []agentModalAction{
			{ID: "hook.toggle", Label: toggleLbl, Primary: true},
			{ID: "hook.remove", Label: "Remove"},
		})
	default:
		lines := []configDetailLine{
			{val: "Configure multi-file Agent Diff Review behavior & session approvals.", style: a.base},
		}
		for _, wl := range wrapPlainText("Press Enter on any Review setting to toggle and persist immediately.", innerW) {
			lines = append(lines, configDetailLine{val: wl, style: a.muted})
		}
		c.drawDetailPane(a, area, "Agent Review & Approvals", "Shared across Native & ACP agents", a.accent.Background(a.base.GetBackground()).Bold(true), lines, []agentModalAction{
			{ID: "acp.reset_approvals", Label: "Reset Approvals"},
			{ID: "acp.logs", Label: "ACP Logs"},
		})
	}
}

func (c *agentConfigModal) HandleKey(a *App, m *modal, _ *tcell.EventKey, name string) bool {
	switch name {
	case "tab", "right":
		c.switchTabDelta(a, 1)
		return true
	case "backtab", "shift+tab", "left":
		c.switchTabDelta(a, -1)
		return true
	case "1":
		a.openAgentConfigModal(agentTabProviders, "")
		return true
	case "2":
		a.openAgentConfigModal(agentTabHarness, "")
		return true
	case "3":
		a.openAgentConfigModal(agentTabSkills, "")
		return true
	case "4":
		a.openAgentConfigModal(agentTabMCP, "")
		return true
	case "5":
		a.openAgentConfigModal(agentTabACP, "")
		return true
	case "ctrl+c", "ctrl+shift+c":
		if strings.TrimSpace(c.DetailCopyText) != "" {
			a.writeClipboard(c.DetailCopyText, false)
			a.notify("Copied detail text to clipboard")
			return true
		}
	}

	key := c.selectedItemKey(m)
	switch c.ActiveTab {
	case agentTabProviders:
		switch name {
		case "a":
			a.addCustomNativeProviderWizard()
			return true
		case "m":
			if key != "" && key != "__add_provider__" {
				a.chooseNativeAgentModel(key)
				return true
			}
		case "f":
			if key != "" && key != "__add_provider__" {
				a.fetchNativeAgentModelsAndPick(key, true)
				return true
			}
		case "c":
			if key != "" && key != "__add_provider__" {
				model := ""
				if p, ok := a.cfg.NativeAgent.Providers[key]; ok {
					model = p.DefaultModel
					if key == a.cfg.NativeAgent.DefaultProvider && a.cfg.NativeAgent.DefaultModel != "" {
						model = a.cfg.NativeAgent.DefaultModel
					}
				}
				a.chooseNativeAgentContextWindow(key, model, true)
				return true
			}
		case "k":
			if key != "" && key != "__add_provider__" {
				a.editNativeAgentAPIKey(key)
				return true
			}
		case "u":
			if key != "" && key != "__add_provider__" {
				a.editNativeAgentBaseURL(key)
				return true
			}
		case "s":
			if key != "" && key != "__add_provider__" {
				a.toggleNativeAgentSSHNetwork(key)
				return true
			}
		case "t":
			if key != "" && key != "__add_provider__" {
				if p, ok := a.cfg.NativeAgent.Providers[key]; ok {
					model := p.DefaultModel
					if key == a.cfg.NativeAgent.DefaultProvider && a.cfg.NativeAgent.DefaultModel != "" {
						model = a.cfg.NativeAgent.DefaultModel
					}
					a.testNativeAgentConnection(key, model)
				}
				return true
			}
		case "x", "delete":
			if key != "" && key != "__add_provider__" && !isBuiltinNativeProvider(key) {
				a.deleteCustomNativeProvider(key)
				return true
			}
		}
	case agentTabSkills:
		switch name {
		case "n":
			a.createNewSkillWizard(true)
			return true
		case "r":
			a.refreshAgentSkillsCache()
			a.notify("Reloaded skills catalog")
			a.openAgentConfigModal(agentTabSkills, key)
			return true
		case "e":
			if key != "" && !strings.HasPrefix(key, "__") {
				a.toggleSkillDisabled(key)
				return true
			}
		case "p":
			if key != "" && !strings.HasPrefix(key, "__") {
				a.pinSkillToChat(key)
				return true
			}
		case "o":
			if key != "" && !strings.HasPrefix(key, "__") {
				a.openSkillFileInEditor(key)
				return true
			}
		}
	case agentTabMCP:
		switch name {
		case "a":
			a.addMCPServerWizard()
			return true
		case "t", "r":
			if key != "" && key != "__add_mcp__" {
				a.testOrReconnectMCPServer(key)
				return true
			}
		case "e":
			if key != "" && key != "__add_mcp__" {
				a.toggleMCPServerDisabled(key)
				return true
			}
		case "k":
			if key != "" && key != "__add_mcp__" {
				a.editMCPServerSecret(key)
				return true
			}
		case "l":
			if key != "" && key != "__add_mcp__" {
				a.showMCPServerLogs(key)
				return true
			}
		case "x", "delete":
			if key != "" && key != "__add_mcp__" {
				a.removeMCPServer(key)
				return true
			}
		}
	case agentTabACP:
		switch name {
		case "a":
			a.addExternalACPAgentWizard()
			return true
		case "h":
			a.addNativeHookWizard()
			return true
		case "l":
			a.showACPStderr()
			return true
		case "x", "delete":
			if strings.HasPrefix(key, "hook:") {
				if idx, err := strconv.Atoi(strings.TrimPrefix(key, "hook:")); err == nil {
					a.removeNativeHook(idx)
					return true
				}
			}
		}
	}
	return false
}

func (c *agentConfigModal) switchTabDelta(a *App, delta int) {
	idx := 0
	for i, t := range agentConfigTabOrder {
		if t.id == c.ActiveTab {
			idx = i
			break
		}
	}
	next := (idx + delta + len(agentConfigTabOrder)) % len(agentConfigTabOrder)
	a.openAgentConfigModal(agentConfigTabOrder[next].id, "")
}

func (c *agentConfigModal) HandleMouse(a *App, m *modal, x, y int, fresh bool, wheel int) bool {
	if fresh {
		for _, t := range c.Tabs {
			if t.Rect.contains(x, y) {
				if t.ID != c.ActiveTab {
					a.openAgentConfigModal(t.ID, "")
				}
				return true
			}
		}
	}
	if c.DetailRect.contains(x, y) {
		if wheel != 0 {
			return c.ScrollSecondary(a, m, wheel*2)
		}
		if fresh {
			key := c.selectedItemKey(m)
			for _, hit := range c.DetailHits {
				if hit.Rect.contains(x, y) {
					a.runAgentConfigAction(c, m, hit.ID, key)
					return true
				}
			}
			for _, act := range c.Actions {
				if !act.Disabled && act.Rect.contains(x, y) {
					a.runAgentConfigAction(c, m, act.ID, key)
					return true
				}
			}
		}
		return true
	}
	// Left-pane list click: clicking an unselected item focuses it to inspect & edit on
	// the right pane without accidentally activating an unconfigured provider or toggling
	// a setting; clicking the already-selected item runs its primary action.
	listRight := a.modalRect.X + a.modalRect.W - 1
	if m != nil && m.ListW > 0 {
		listRight = a.modalRect.X + m.ListW
	}
	if fresh && m != nil && x > a.modalRect.X && x < listRight && y >= m.ListY && y < m.ListY+m.ListH {
		idx := y - m.ListY + m.Top
		if idx >= 0 && idx < len(m.Visible) {
			if idx != m.Selected {
				m.Selected = idx
				c.DetailTop = 0
				return true
			}
			a.modalAccept()
			return true
		}
	}
	return false
}

func (a *App) runAgentConfigAction(c *agentConfigModal, m *modal, actionID, key string) {
	switch actionID {
	case "prov.add":
		a.addCustomNativeProviderWizard()
	case "prov.activate":
		a.activateNativeProvider(key)
	case "prov.model":
		a.chooseNativeAgentModel(key)
	case "prov.fetch":
		a.fetchNativeAgentModelsAndPick(key, true)
	case "prov.ctx":
		model := ""
		if p, ok := a.cfg.NativeAgent.Providers[key]; ok {
			model = p.DefaultModel
			if key == a.cfg.NativeAgent.DefaultProvider && a.cfg.NativeAgent.DefaultModel != "" {
				model = a.cfg.NativeAgent.DefaultModel
			}
		}
		a.chooseNativeAgentContextWindow(key, model, true)
	case "prov.maxout":
		a.chooseNativeAgentMaxOutput(key, true)
	case "prov.ssh":
		a.toggleNativeAgentSSHNetwork(key)
	case "prov.key":
		a.editNativeAgentAPIKey(key)
	case "prov.url":
		a.editNativeAgentBaseURL(key)
	case "prov.test":
		if p, ok := a.cfg.NativeAgent.Providers[key]; ok {
			model := p.DefaultModel
			if key == a.cfg.NativeAgent.DefaultProvider && a.cfg.NativeAgent.DefaultModel != "" {
				model = a.cfg.NativeAgent.DefaultModel
			}
			a.testNativeAgentConnection(key, model)
		}
	case "prov.open":
		a.closeModal(true)
		a.selectACPAgent(config.NativeAgentID, "SunBook Native", config.AgentConfig{})
	case "prov.delete":
		a.deleteCustomNativeProvider(key)
	case "harness.apply":
		if m != nil && m.Selected >= 0 && m.Selected < len(m.Visible) && m.Visible[m.Selected].Action != nil {
			m.Visible[m.Selected].Action()
		}
	case "detail.copy":
		if strings.TrimSpace(c.DetailCopyText) != "" {
			a.writeClipboard(c.DetailCopyText, false)
			a.notify("Copied detail text to clipboard")
		}
	case "skill.create":
		a.createNewSkillWizard(key == "__new_ws_skill__")
	case "skill.new_ws":
		a.createNewSkillWizard(true)
	case "skill.toggle":
		a.toggleSkillDisabled(key)
	case "skill.pin":
		a.pinSkillToChat(key)
	case "skill.open":
		a.openSkillFileInEditor(key)
	case "skill.reload":
		a.refreshAgentSkillsCache()
		a.notify("Reloaded skills catalog")
		a.openAgentConfigModal(agentTabSkills, key)
	case "mcp.add":
		a.addMCPServerWizard()
	case "mcp.test":
		a.testOrReconnectMCPServer(key)
	case "mcp.toggle":
		a.toggleMCPServerDisabled(key)
	case "mcp.edit":
		a.editMCPServerMenu(key)
	case "mcp.secret":
		a.editMCPServerSecret(key)
	case "mcp.logs":
		a.showMCPServerLogs(key)
	case "mcp.remove":
		a.removeMCPServer(key)
	case "acp.add":
		a.addExternalACPAgentWizard()
	case "hook.add":
		a.addNativeHookWizard()
	case "acp.connect":
		id := strings.TrimPrefix(key, "acp:")
		agents := a.cfg.Agents
		if len(agents) == 0 {
			agents = config.DefaultAgents()
		}
		if ag, ok := agents[id]; ok {
			a.closeModal(true)
			a.selectACPAgent(id, ag.EffectiveName(id), ag)
		}
	case "acp.edit":
		a.editExternalACPAgentCommand(strings.TrimPrefix(key, "acp:"))
	case "acp.toggle":
		a.toggleExternalACPAgent(strings.TrimPrefix(key, "acp:"))
	case "acp.logs":
		a.showACPStderr()
	case "acp.reset_approvals":
		a.resetACPApprovals()
	case "hook.toggle":
		if idx, err := strconv.Atoi(strings.TrimPrefix(key, "hook:")); err == nil {
			a.toggleNativeHook(idx)
		}
	case "hook.remove":
		if idx, err := strconv.Atoi(strings.TrimPrefix(key, "hook:")); err == nil {
			a.removeNativeHook(idx)
		}
	}
	_ = c
}

// openAgentConfigModal opens SunBook's 5-tab split-pane Agent Control Center.
func (a *App) openAgentConfigModal(tab, selectKey string) {
	na := a.cfg.NativeAgent
	if len(na.Providers) == 0 {
		na.Providers = config.DefaultNativeAgentProviders()
		a.cfg.NativeAgent = na
	}
	if tab == "" {
		tab = agentTabProviders
	}
	ctrl := newAgentConfigModal(tab)
	var (
		items    []item
		subtitle string
		hint     string
	)
	provID, _, activeModel := config.ResolveActiveNativeProvider(na, a.cfg.AgentSecrets)

	switch tab {
	case agentTabProviders:
		subtitle = fmt.Sprintf("Active: %s / %s", provID, nonEmpty(activeModel, "unset"))
		hint = "Click left to inspect · Click right fields to edit · Enter guides setup · Tab/1-5 Tabs · Esc Close"
		for _, id := range config.SortedProviderIDs(na.Providers) {
			id := id
			p := na.Providers[id]
			_, ksrc := config.ResolveProviderAPIKey(id, p, a.cfg.AgentSecrets)
			badge := "warn"
			status := "needs key"
			needsKey := id != "ollama" && ksrc == ""
			if p.Disabled {
				badge = "error"
				status = "disabled"
			} else if ksrc != "" {
				badge = "ready"
				status = "ready"
			} else if id == "ollama" {
				badge = "info"
				status = "local"
			}
			lbl := p.EffectiveName(id)
			isActiveProv := id == provID
			if isActiveProv {
				lbl = "● " + lbl
				badge = "active"
			}
			mod := p.DefaultModel
			if isActiveProv && activeModel != "" {
				mod = activeModel
			}
			items = append(items, item{
				Label:     lbl,
				Detail:    fmt.Sprintf("%s · %s", shortModelLabel(mod), status),
				Path:      id,
				BadgeKind: badge,
				Action: func() {
					switch {
					case needsKey:
						a.editNativeAgentAPIKey(id)
					case !isActiveProv:
						a.activateNativeProvider(id)
					default:
						a.chooseNativeAgentModel(id)
					}
				},
			})
		}
		items = append(items, item{
			Label:     "+ Add Custom Provider…",
			Detail:    "OpenAI-compat / Anthropic / Gemini",
			Path:      "__add_provider__",
			BadgeKind: "info",
			Action:    a.addCustomNativeProviderWizard,
		})

	case agentTabHarness:
		subtitle = fmt.Sprintf("Mode: %s · Steps: %s · Thinking: %s", na.EffectiveMode(), formatMaxStepsLabel(na.EffectiveMaxSteps(), "unlimited"), na.UI.EffectiveThinkingDisplay())
		hint = "Tab/1-5 Tabs · Enter Edit/Toggle · Ctrl+C Copy · Ctrl+↑/↓ Scroll · Esc Close"
		items = a.buildHarnessSettingsItems()

	case agentTabSkills:
		skList := a.agentSkills()
		enabled := 0
		for _, sk := range skList {
			if !sk.Disabled {
				enabled++
			}
		}
		subtitle = fmt.Sprintf("%d/%d skill(s) enabled · .sunbook / .agents / .claude / user", enabled, len(skList))
		hint = "Tab/1-5 Tabs · Enter/e Toggle · p Pin to Chat · o Open · n New · r Reload · Esc Close"
		for _, sk := range skList {
			sk := sk
			stLbl := "ON"
			badge := "ready"
			if sk.Disabled {
				stLbl = "OFF"
				badge = "warn"
			}
			items = append(items, item{
				Label:     sk.ID,
				Detail:    fmt.Sprintf("%s · %s", sk.ScopeTag(), stLbl),
				Path:      sk.ID,
				BadgeKind: badge,
				Action:    func() { a.toggleSkillDisabled(sk.ID) },
			})
		}
		items = append(items,
			item{
				Label:     "+ New Workspace Skill…",
				Detail:    ".sunbook/skills/",
				Path:      "__new_ws_skill__",
				BadgeKind: "info",
				Action:    func() { a.createNewSkillWizard(true) },
			},
			item{
				Label:     "+ New User Global Skill…",
				Detail:    "user:skills/",
				Path:      "__new_user_skill__",
				BadgeKind: "info",
				Action:    func() { a.createNewSkillWizard(false) },
			},
		)

	case agentTabMCP:
		snaps := a.agentMCPStatuses()
		conn, tot := a.agentMCPCounts()
		subtitle = fmt.Sprintf("%d/%d enabled MCP server(s) connected · Tools + Resources + Prompts", conn, tot)
		hint = "Tab/1-5 Tabs · Enter Edit · t Test/Reconnect · e Toggle · k Secret · a Add · x Del · Esc Close"
		for _, st := range snaps {
			st := st
			badge := ""
			dot := "○"
			detail := st.State
			switch st.State {
			case tools.MCPStateConnected:
				badge = "ready"
				dot = "●"
				detail = fmt.Sprintf("%dT/%dR/%dP", len(st.Tools), len(st.Resources), len(st.Prompts))
			case tools.MCPStateConnecting:
				badge = "connecting"
				dot = "◐"
				detail = "connecting…"
			case tools.MCPStateError:
				badge = "error"
				dot = "✗"
				detail = "error"
			case tools.MCPStateDisabled:
				detail = "disabled"
			}
			if st.Source != "global" {
				detail += " · WS"
			}
			items = append(items, item{
				Label:     dot + " " + st.ID,
				Detail:    detail,
				Path:      st.ID,
				BadgeKind: badge,
				Action: func() {
					if st.Source == "global" {
						a.editMCPServerMenu(st.ID)
					} else {
						a.testOrReconnectMCPServer(st.ID)
					}
				},
			})
		}
		items = append(items, item{
			Label:     "+ Add MCP Server…",
			Detail:    "stdio or Streamable HTTP",
			Path:      "__add_mcp__",
			BadgeKind: "info",
			Action:    a.addMCPServerWizard,
		})

	case agentTabACP:
		subtitle = "External ACP Agents, Lifecycle Hooks & Multi-File Diff Review"
		hint = "Tab/1-5 Tabs · Enter Open/Toggle · a Add ACP · h Add Hook · l Logs · Esc Close"
		agents := a.cfg.Agents
		if len(agents) == 0 {
			agents = config.DefaultAgents()
		}
		ids := make([]string, 0, len(agents))
		for id := range agents {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			id := id
			ag := agents[id]
			badge := "ready"
			det := ag.Command
			if ag.Disabled {
				badge = "warn"
				det = "disabled"
			}
			items = append(items, item{
				Label:     "ACP: " + ag.EffectiveName(id),
				Detail:    det,
				Path:      "acp:" + id,
				BadgeKind: badge,
				Action: func() {
					if ag.Disabled {
						a.toggleExternalACPAgent(id)
						return
					}
					a.closeModal(true)
					a.selectACPAgent(id, ag.EffectiveName(id), ag)
				},
			})
		}
		items = append(items, item{
			Label:     "+ Add External ACP Agent…",
			Detail:    "stdio ACP v1",
			Path:      "__add_acp__",
			BadgeKind: "info",
			Action:    a.addExternalACPAgentWizard,
		})
		for i, hk := range na.Hooks {
			idx := i
			badge := "info"
			det := hk.Command
			if hk.Disabled {
				badge = "warn"
				det = "disabled"
			}
			items = append(items, item{
				Label:     fmt.Sprintf("Hook: %s (%s)", hk.Event, nonEmpty(hk.MatchTool, "*")),
				Detail:    det,
				Path:      fmt.Sprintf("hook:%d", idx),
				BadgeKind: badge,
				Action:    func() { a.toggleNativeHook(idx) },
			})
		}
		items = append(items, item{
			Label:     "+ Add Lifecycle Hook…",
			Detail:    "PreToolUse / PostEdit / Stop",
			Path:      "__add_hook__",
			BadgeKind: "info",
			Action:    a.addNativeHookWizard,
		})
		autoSave := "On"
		if !a.cfg.AgentReview.EffectiveAutoSaveOnReject() {
			autoSave = "Off"
		}
		autoCtx := "On"
		if !a.cfg.AgentReview.EffectiveAutoAttachContext() {
			autoCtx = "Off"
		}
		items = append(items,
			item{
				Label:  "Review: Auto-Save Clean Files on Reject",
				Detail: autoSave,
				Path:   "review:autoSave",
				Action: func() {
					next := !a.cfg.AgentReview.EffectiveAutoSaveOnReject()
					a.cfg.AgentReview.AutoSaveOnReject = config.BoolPtr(next)
					if a.cfg.FilePath != "" {
						_ = config.SaveAgentReview(a.cfg.FilePath, a.cfg.AgentReview)
					}
					a.openAgentConfigModal(agentTabACP, "review:autoSave")
				},
			},
			item{
				Label:  "Review: Auto-Attach Active File & Selection",
				Detail: autoCtx,
				Path:   "review:autoCtx",
				Action: func() {
					next := !a.cfg.AgentReview.EffectiveAutoAttachContext()
					a.cfg.AgentReview.AutoAttachContext = config.BoolPtr(next)
					if a.acp != nil {
						a.acp.attachActiveFile = next
						a.acp.attachSelection = next
					}
					if a.cfg.FilePath != "" {
						_ = config.SaveAgentReview(a.cfg.FilePath, a.cfg.AgentReview)
					}
					a.openAgentConfigModal(agentTabACP, "review:autoCtx")
				},
			},
			item{
				Label:  "Review: Default Diff View Mode",
				Detail: a.cfg.AgentReview.EffectiveViewMode(),
				Path:   "review:viewMode",
				Action: func() {
					if a.cfg.AgentReview.EffectiveViewMode() == "split" {
						a.cfg.AgentReview.DefaultViewMode = "unified"
					} else {
						a.cfg.AgentReview.DefaultViewMode = "split"
					}
					if a.agentReview != nil {
						a.agentReview.ViewMode = a.cfg.AgentReview.EffectiveViewMode()
					}
					if a.cfg.FilePath != "" {
						_ = config.SaveAgentReview(a.cfg.FilePath, a.cfg.AgentReview)
					}
					a.openAgentConfigModal(agentTabACP, "review:viewMode")
				},
			},
		)
	}

	selected := 0
	if selectKey != "" {
		for i, it := range items {
			if it.Path == selectKey {
				selected = i
				break
			}
		}
	} else if tab == agentTabProviders {
		for i, it := range items {
			if it.Path == provID {
				selected = i
				break
			}
		}
	}

	a.setModal(&modal{
		Kind:     modalKindAgentConfig,
		Content:  ctrl,
		Title:    "Configure SunBook Native Agent",
		Subtitle: subtitle,
		Items:    items,
		Selected: selected,
		Hint:     hint,
	})
}

func (a *App) openAgentSkillsManager() {
	a.openAgentConfigModal(agentTabSkills, "")
}

func (a *App) openAgentMCPManager() {
	a.openAgentConfigModal(agentTabMCP, "")
}

// --- Providers Actions ---

func isBuiltinNativeProvider(id string) bool {
	switch id {
	case "anthropic", "openai", "gemini", "deepseek", "ollama":
		return true
	}
	return false
}

func (a *App) activateNativeProvider(provID string) {
	p, ok := a.cfg.NativeAgent.Providers[provID]
	if !ok {
		return
	}
	p.Disabled = false
	a.cfg.NativeAgent.Providers[provID] = p
	a.cfg.NativeAgent.DefaultProvider = provID
	a.cfg.NativeAgent.DefaultModel = p.DefaultModel
	a.persistNativeAgentConfig()
	a.notify("Active Native Agent provider: " + p.EffectiveName(provID))
	a.openAgentConfigModal(agentTabProviders, provID)
}

func (a *App) chooseNativeAgentModel(provID string) {
	a.openNativeModelPicker(provID, true, true)
}

func presetModelsForProvider(id, kind string) []string {
	switch id {
	case "anthropic":
		return []string{"claude-sonnet-4-5", "claude-opus-4-6", "claude-haiku-4-5", "claude-3-7-sonnet-latest"}
	case "openai":
		return []string{"gpt-5.2", "gpt-5", "gpt-4.1", "gpt-4.1-mini", "o4-mini", "o3"}
	case "gemini":
		return []string{"gemini-2.5-pro", "gemini-2.5-flash", "gemini-2.0-flash"}
	case "deepseek":
		return []string{"deepseek-chat", "deepseek-reasoner"}
	case "ollama":
		return []string{"qwen3-coder", "qwen2.5-coder:14b", "deepseek-r1:14b", "llama3.3"}
	}
	switch kind {
	case "anthropic":
		return []string{"claude-sonnet-4-5", "claude-opus-4-6"}
	case "gemini":
		return []string{"gemini-2.5-pro", "gemini-2.5-flash"}
	default:
		return []string{"gpt-4.1", "qwen3-coder"}
	}
}

func (a *App) addCustomNativeProviderWizard() {
	a.prompt("New Provider ID (e.g. openrouter, vllm)", "", func(id string) {
		id = strings.TrimSpace(id)
		if id == "" || strings.ContainsAny(id, " \t/\\") {
			a.notify("Invalid provider ID")
			a.openAgentConfigModal(agentTabProviders, "")
			return
		}
		if _, exists := a.cfg.NativeAgent.Providers[id]; exists {
			a.notify("Provider " + id + " already exists")
			a.openAgentConfigModal(agentTabProviders, id)
			return
		}
		kinds := []struct{ id, desc string }{
			{"openai-chat", "OpenAI Chat Completions compatible (OpenRouter, vLLM, DeepSeek, Ollama)"},
			{"openai-responses", "OpenAI Responses API"},
			{"anthropic", "Anthropic Messages API"},
			{"gemini", "Google Gemini GenerateContent API"},
		}
		var items []item
		for _, k := range kinds {
			k := k
			items = append(items, item{
				Label:  k.id,
				Detail: k.desc,
				Action: func() {
					a.prompt("Base URL for "+id, "https://", func(rawURL string) {
						rawURL = strings.TrimSpace(rawURL)
						if err := config.ValidateEndpointURL(rawURL, "baseURL"); err != nil {
							a.notify(err.Error())
							a.openAgentConfigModal(agentTabProviders, "")
							return
						}
						a.setModal(&modal{
							Title:        "API Key for " + id + " (optional)",
							Subtitle:     "Stored in 0600 .agent-secrets.json · leave blank if local/no-auth · auto-fetches models next",
							InputEnabled: true,
							Secret:       true,
							Compact:      true,
							Placeholder:  "Enter API key or press Enter to skip…",
							Submit: func(apiKey string, _ int) {
								if len(a.cfg.NativeAgent.Providers) == 0 {
									a.cfg.NativeAgent.Providers = config.DefaultNativeAgentProviders()
								}
								a.cfg.NativeAgent.Providers[id] = config.LLMProviderConfig{
									Kind:    k.id,
									Name:    id,
									BaseURL: rawURL,
								}
								a.cfg.NativeAgent.DefaultProvider = id
								apiKey = strings.TrimSpace(apiKey)
								if apiKey != "" {
									if a.cfg.AgentSecrets == nil {
										a.cfg.AgentSecrets = make(map[string]string)
									}
									a.cfg.AgentSecrets[id] = apiKey
									if a.cfg.FilePath != "" {
										_ = config.SaveAgentSecrets(a.cfg.FilePath, a.cfg.AgentSecrets)
									}
								}
								a.persistNativeAgentConfig()
								a.notify("Added custom provider " + id)
								a.fetchNativeAgentModelsAndPick(id, true)
							},
						})
					})
				},
			})
		}
		a.setModal(&modal{
			Title:      "API Adapter Kind for " + id,
			Compact:    true,
			AutoHeight: true,
			Items:      items,
			Hint:       "Enter selects API adapter · Esc cancels",
		})
	})
}

func (a *App) deleteCustomNativeProvider(provID string) {
	if isBuiltinNativeProvider(provID) {
		a.notify("Built-in providers cannot be deleted")
		return
	}
	delete(a.cfg.NativeAgent.Providers, provID)
	if a.cfg.NativeAgent.DefaultProvider == provID {
		a.cfg.NativeAgent.DefaultProvider = ""
		a.cfg.NativeAgent.DefaultModel = ""
	}
	if a.cfg.AgentSecrets != nil {
		delete(a.cfg.AgentSecrets, provID)
		if a.cfg.FilePath != "" {
			_ = config.SaveAgentSecrets(a.cfg.FilePath, a.cfg.AgentSecrets)
		}
	}
	a.persistNativeAgentConfig()
	a.notify("Removed custom provider " + provID)
	a.openAgentConfigModal(agentTabProviders, "")
}

// --- Harness Settings Tab ---

type harnessMeta struct {
	title, current, defVal, configKey, desc, note string
}

func harnessSettingMeta(a *App, key string) harnessMeta {
	na := a.cfg.NativeAgent
	switch key {
	case "h:mode":
		return harnessMeta{"Default Mode", na.EffectiveMode(), "auto", "nativeAgent.defaultMode",
			"Controls the starting execution mode for new sessions: auto (read/edit + approved commands), plan (read-only planning), ask (strictly read-only Q&A using path-guarded tools), or bypass (skip tool/command confirmation prompts inside workspace trust & PathGuard).",
			"Can also be switched mid-session via the Mode dropdown below the input box, Shift+Tab, or /auto /plan /ask /bypass."}
	case "h:effort":
		return harnessMeta{"Reasoning Effort", nonEmpty(na.ReasoningEffort, "off"), "off", "nativeAgent.reasoningEffort",
			"Controls extended thinking / reasoning budget for supported Claude, OpenAI reasoning, and Gemini models (off / low / medium / high / max).",
			"Takes effect immediately on the active Native Agent session."}
	case "h:ctxWin":
		cur := "Auto (200K fallback)"
		if na.ContextWindow > 0 {
			cur = formatCompactTokens(na.ContextWindow) + " tokens"
		}
		return harnessMeta{"Context Window Override", cur, "Auto (200K fallback)", "nativeAgent.contextWindow",
			"Global context window token budget (8K–2M, or Auto to use per-model/provider catalog with 200K fallback). Applies live without restarting the session.",
			"You can also override context window per provider (Providers tab → c) or inline via /context 400k."}
	case "h:maxOut":
		cur := "Auto (16K fallback)"
		if na.MaxOutputTokens > 0 {
			cur = formatCompactTokens(na.MaxOutputTokens) + " tokens"
		}
		return harnessMeta{"Max Output Tokens", cur, "Auto (16K fallback)", "nativeAgent.maxOutputTokens",
			"Global maximum output token limit (256–200K, or Auto to use model default). Reserved when computing Auto-Compact input headroom.",
			"Applies immediately to the active Native Agent session."}
	case "h:autoCompact":
		return harnessMeta{"Auto-Compact Context", onOff(na.EffectiveAutoCompact()), "On", "nativeAgent.autoCompact",
			"Automatically runs 2-stage compaction when prompt tokens approach the effective input budget: Stage 1 micro-prunes old tool outputs, Stage 2 summarizes older turns while preserving recent context and falling back extractively if summarization fails.",
			"Original conversation nodes remain preserved in the JSONL session tree; run /compact manually anytime."}
	case "h:subagent":
		cur := "Same as main provider"
		if na.SubagentProvider != "" || na.SubagentModel != "" {
			cur = strings.Trim(na.SubagentProvider+"/"+na.SubagentModel, "/")
		}
		return harnessMeta{"Subagent Routing", cur, "Main provider", "nativeAgent.subagentProvider / subagentModel",
			"Optional fast/cheap provider & model used by spawn_subagent for isolated codebase exploration and review.",
			"Format: provider/model or leave empty to reuse the primary provider."}
	case "h:maxSteps":
		return harnessMeta{"Max Steps Per Turn", formatMaxStepsLabel(na.EffectiveMaxSteps(), "Unlimited"), "0 (unlimited)", "nativeAgent.maxStepsPerTurn",
			fmt.Sprintf("Optional cap on model-tool loop iterations per user request (0 = unlimited, or 1–%d). Like Pi, the harness normally runs until the model finishes; semantic loop guardrails, the optional cost budget, and compaction limits stop runaway turns, and you can steer mid-run (Enter) or queue a follow-up (Alt+Enter).", config.MaxStepsPerTurnLimit),
			"Applies immediately to the active Native Agent session."}
	case "h:maxCost":
		cur := "Unlimited"
		if na.MaxCostUSDPerTurn > 0 {
			cur = fmt.Sprintf("$%.2f", na.MaxCostUSDPerTurn)
		}
		return harnessMeta{"Max Cost Per Turn (USD)", cur, "0 (unlimited)", "nativeAgent.maxCostUSDPerTurn",
			"Optional estimated USD guardrail per turn (0–1000). Set to 0 to disable.",
			"When exceeded, the harness pauses cleanly so you can review and continue. Applies immediately to the active session."}
	case "h:compact":
		return harnessMeta{"Compaction Threshold", fmt.Sprintf("%.0f%%", na.EffectiveCompactionThreshold()*100), "80%", "nativeAgent.compactionThreshold",
			"Effective input-budget utilization ratio (0.40–0.95) at which automatic 2-stage compaction triggers.",
			"Original conversation nodes remain safely preserved in the JSONL session tree."}
	case "h:autoLSP":
		return harnessMeta{"Auto LSP Verification", onOff(na.EffectiveAutoLSPVerify()), "On", "nativeAgent.autoLSPVerify",
			"Automatically waits for active LSP diagnostics after edit_file and injects newly introduced errors directly back into the tool result.",
			"Strongly recommended for Go, TypeScript, Python, and Rust repositories."}
	case "h:repoMap":
		return harnessMeta{"Tree-sitter Repo Map", onOff(na.EffectiveEnableRepoMap()), "On", "nativeAgent.enableRepoMap",
			"Includes a token-budgeted symbol skeleton of the repository in the prompt-cached project context section.",
			"Gives the agent structural awareness across files without burning tool calls."}
	case "h:sandbox":
		return harnessMeta{"OS Command Sandbox", onOff(na.SandboxCommands), "Off", "nativeAgent.sandboxCommands",
			"Wraps local run_command invocations in an OS sandbox (macOS Seatbelt) restricting writes to the workspace and temp directories and denying reads of credential folders.",
			"Applies to local workspaces; remote SSH commands run inside the remote workspace boundary."}
	case "h:sensitive":
		return harnessMeta{"Sensitive File Policy", na.EffectiveSensitiveFilePolicy(), "confirm", "nativeAgent.sensitiveFilePolicy",
			"Governs agent reads of sensitive files like .env, private keys, and credential configs: confirm (prompt), block (always deny), or allow.",
			"Applies across read_file, search_files, and git_inspect."}
	case "h:cmdPerm":
		return harnessMeta{"Require Command Permission", onOff(na.EffectiveRequireCommandPermission()), "On", "nativeAgent.requireCommandPermission",
			"Prompts via SunBook's permission overlay before running shell commands via run_command.",
			"High-risk destructive commands always require explicit single-use confirmation."}
	case "h:permTimeout":
		return harnessMeta{"Permission Timeout", fmt.Sprintf("%ds", na.EffectivePermissionTimeoutSec()), "600s", "nativeAgent.permissionTimeoutSec",
			"Maximum time (30–3600s) a queued permission prompt waits before auto-cancelling.",
			"You can minimize pending prompts with Esc and reopen them anytime with Ctrl+K P."}
	case "h:thinkUI":
		return harnessMeta{"UI: Thinking Chain Display", na.UI.EffectiveThinkingDisplay(), "stream_collapse", "nativeAgent.ui.thinkingDisplay",
			"Controls how Chain-of-Thought blocks behave in the Agent panel: stream_collapse (live rolling preview while reasoning, auto-collapse when answer starts), collapsed (always collapsed), or expanded (always expanded).",
			"Press 't' in transcript focus to toggle all thinking blocks anytime."}
	case "h:showArgs":
		return harnessMeta{"UI: Show Tool Arguments", onOff(na.UI.EffectiveShowToolArgs()), "On", "nativeAgent.ui.showToolArgs",
			"Displays formatted key-value tool arguments inside expanded tool call cards.",
			"Secret-like parameter keys (token/password/apiKey) are automatically masked."}
	case "h:showTS":
		return harnessMeta{"UI: Show Message Timestamps", onOff(na.UI.EffectiveShowTimestamps()), "On", "nativeAgent.ui.showTimestamps",
			"Shows local HH:MM timestamps on User and Assistant message headers.",
			"Applies immediately to rendered transcript blocks."}
	case "h:compatSkills":
		return harnessMeta{"Skills: Compat Directories", onOff(!na.Skills.DisableCompatDirs), "On", "nativeAgent.skills.disableCompatDirs",
			"When enabled, automatically discovers skills in .agents/skills, .claude/skills, ~/.agents/skills, and ~/.claude/skills in addition to SunBook's native .sunbook/skills and user config/skills.",
			"SunBook native .sunbook/skills always takes highest precedence on name collisions."}
	}
	return harnessMeta{title: "Harness Settings", desc: "Select a setting on the left to inspect and edit."}
}

// formatMaxStepsLabel renders an optional step cap, using zeroLabel for 0 (unlimited).
func formatMaxStepsLabel(n int, zeroLabel string) string {
	if n <= 0 {
		return zeroLabel
	}
	return strconv.Itoa(n)
}

func (a *App) buildHarnessSettingsItems() []item {
	na := a.cfg.NativeAgent
	subVal := "main"
	if na.SubagentProvider != "" || na.SubagentModel != "" {
		subVal = strings.Trim(na.SubagentProvider+"/"+na.SubagentModel, "/")
	}
	costVal := "off"
	if na.MaxCostUSDPerTurn > 0 {
		costVal = fmt.Sprintf("$%.2f", na.MaxCostUSDPerTurn)
	}
	ctxVal := "auto"
	if na.ContextWindow > 0 {
		ctxVal = formatCompactTokens(na.ContextWindow)
	}
	outVal := "auto"
	if na.MaxOutputTokens > 0 {
		outVal = formatCompactTokens(na.MaxOutputTokens)
	}
	return []item{
		{
			Label: "Default Mode", Detail: na.EffectiveMode(), Path: "h:mode", BadgeKind: "info",
			Action: func() {
				a.chooseNativeAgentModeModal(true)
			},
		},
		{
			Label: "Reasoning Effort", Detail: nonEmpty(na.ReasoningEffort, "off"), Path: "h:effort", BadgeKind: "info",
			Action: func() {
				a.chooseNativeAgentEffortModal(true)
			},
		},
		{
			Label: "Context Window", Detail: ctxVal, Path: "h:ctxWin", BadgeKind: "info",
			Action: func() {
				a.chooseNativeAgentContextWindow("", "", true)
			},
		},
		{
			Label: "Max Output Tokens", Detail: outVal, Path: "h:maxOut",
			Action: func() {
				a.chooseNativeAgentMaxOutput("", true)
			},
		},
		{
			Label: "Auto-Compact", Detail: onOff(na.EffectiveAutoCompact()), Path: "h:autoCompact", BadgeKind: "info",
			Action: func() {
				next := !a.cfg.NativeAgent.EffectiveAutoCompact()
				a.cfg.NativeAgent.AutoCompact = config.BoolPtr(next)
				a.persistNativeAgentConfig()
				a.applyNativeRuntimeConfigNow()
				a.openAgentConfigModal(agentTabHarness, "h:autoCompact")
			},
		},
		{
			Label: "Subagent Provider/Model", Detail: subVal, Path: "h:subagent",
			Action: func() {
				cur := strings.Trim(a.cfg.NativeAgent.SubagentProvider+"/"+a.cfg.NativeAgent.SubagentModel, "/")
				a.prompt("Subagent provider/model (blank = main)", cur, func(val string) {
					val = strings.TrimSpace(val)
					if val == "" {
						a.cfg.NativeAgent.SubagentProvider = ""
						a.cfg.NativeAgent.SubagentModel = ""
					} else if p, m, ok := strings.Cut(val, "/"); ok {
						a.cfg.NativeAgent.SubagentProvider = strings.TrimSpace(p)
						a.cfg.NativeAgent.SubagentModel = strings.TrimSpace(m)
					} else {
						a.cfg.NativeAgent.SubagentModel = val
					}
					a.persistNativeAgentConfig()
					a.openAgentConfigModal(agentTabHarness, "h:subagent")
				})
			},
		},
		{
			Label: "Max Steps / Turn", Detail: formatMaxStepsLabel(na.EffectiveMaxSteps(), "off"), Path: "h:maxSteps",
			Action: func() {
				a.prompt(fmt.Sprintf("Max Steps Per Turn (0 = unlimited, max %d)", config.MaxStepsPerTurnLimit), strconv.Itoa(na.EffectiveMaxSteps()), func(val string) {
					if n, err := strconv.Atoi(strings.TrimSpace(val)); err == nil && n >= 0 && n <= config.MaxStepsPerTurnLimit {
						a.cfg.NativeAgent.MaxStepsPerTurn = n
						a.persistNativeAgentConfig()
						a.applyNativeRuntimeConfigNow()
					} else {
						a.notify(fmt.Sprintf("Max steps must be 0 (unlimited) or an integer up to %d", config.MaxStepsPerTurnLimit))
					}
					a.openAgentConfigModal(agentTabHarness, "h:maxSteps")
				})
			},
		},
		{
			Label: "Max Cost / Turn (USD)", Detail: costVal, Path: "h:maxCost",
			Action: func() {
				a.prompt("Max Cost USD Per Turn (0 = unlimited)", fmt.Sprintf("%.2f", na.MaxCostUSDPerTurn), func(val string) {
					if f, err := strconv.ParseFloat(strings.TrimSpace(val), 64); err == nil && f >= 0 && f <= 1000 {
						a.cfg.NativeAgent.MaxCostUSDPerTurn = f
						a.persistNativeAgentConfig()
						a.applyNativeRuntimeConfigNow()
					} else {
						a.notify("Cost budget must be between 0 and 1000")
					}
					a.openAgentConfigModal(agentTabHarness, "h:maxCost")
				})
			},
		},
		{
			Label: "Compaction Threshold", Detail: fmt.Sprintf("%.2f", na.EffectiveCompactionThreshold()), Path: "h:compact",
			Action: func() {
				a.prompt("Compaction Threshold (0.40–0.95)", fmt.Sprintf("%.2f", na.EffectiveCompactionThreshold()), func(val string) {
					if f, err := strconv.ParseFloat(strings.TrimSpace(val), 64); err == nil && f >= 0.40 && f <= 0.95 {
						a.cfg.NativeAgent.CompactionThreshold = f
						a.persistNativeAgentConfig()
						a.applyNativeRuntimeConfigNow()
					} else {
						a.notify("Compaction threshold must be between 0.40 and 0.95")
					}
					a.openAgentConfigModal(agentTabHarness, "h:compact")
				})
			},
		},
		{
			Label: "Auto LSP Verification", Detail: onOff(na.EffectiveAutoLSPVerify()), Path: "h:autoLSP",
			Action: func() {
				next := !a.cfg.NativeAgent.EffectiveAutoLSPVerify()
				a.cfg.NativeAgent.AutoLSPVerify = &next
				a.persistNativeAgentConfig()
				a.openAgentConfigModal(agentTabHarness, "h:autoLSP")
			},
		},
		{
			Label: "Tree-sitter Repo Map", Detail: onOff(na.EffectiveEnableRepoMap()), Path: "h:repoMap",
			Action: func() {
				next := !a.cfg.NativeAgent.EffectiveEnableRepoMap()
				a.cfg.NativeAgent.EnableRepoMap = &next
				a.persistNativeAgentConfig()
				a.openAgentConfigModal(agentTabHarness, "h:repoMap")
			},
		},
		{
			Label: "OS Command Sandbox", Detail: onOff(na.SandboxCommands), Path: "h:sandbox",
			Action: func() {
				a.cfg.NativeAgent.SandboxCommands = !a.cfg.NativeAgent.SandboxCommands
				a.persistNativeAgentConfig()
				a.openAgentConfigModal(agentTabHarness, "h:sandbox")
			},
		},
		{
			Label: "Sensitive File Policy", Detail: na.EffectiveSensitiveFilePolicy(), Path: "h:sensitive",
			Action: func() {
				order := []string{"confirm", "block", "allow"}
				cur := na.EffectiveSensitiveFilePolicy()
				next := order[0]
				for i, v := range order {
					if v == cur {
						next = order[(i+1)%len(order)]
						break
					}
				}
				a.cfg.NativeAgent.SensitiveFilePolicy = next
				a.persistNativeAgentConfig()
				a.openAgentConfigModal(agentTabHarness, "h:sensitive")
			},
		},
		{
			Label: "Require Cmd Permission", Detail: onOff(na.EffectiveRequireCommandPermission()), Path: "h:cmdPerm",
			Action: func() {
				next := !a.cfg.NativeAgent.EffectiveRequireCommandPermission()
				a.cfg.NativeAgent.RequireCommandPermission = &next
				a.persistNativeAgentConfig()
				a.openAgentConfigModal(agentTabHarness, "h:cmdPerm")
			},
		},
		{
			Label: "Permission Timeout", Detail: fmt.Sprintf("%ds", na.EffectivePermissionTimeoutSec()), Path: "h:permTimeout",
			Action: func() {
				a.prompt("Permission Timeout Seconds (30–3600)", strconv.Itoa(na.EffectivePermissionTimeoutSec()), func(val string) {
					if n, err := strconv.Atoi(strings.TrimSpace(val)); err == nil && n >= 30 && n <= 3600 {
						a.cfg.NativeAgent.PermissionTimeoutSec = n
						a.persistNativeAgentConfig()
					} else {
						a.notify("Timeout must be between 30 and 3600 seconds")
					}
					a.openAgentConfigModal(agentTabHarness, "h:permTimeout")
				})
			},
		},
		{
			Label: "UI: Thinking Display", Detail: na.UI.EffectiveThinkingDisplay(), Path: "h:thinkUI", BadgeKind: "info",
			Action: func() {
				order := []string{config.ThinkingDisplayStreamCollapse, config.ThinkingDisplayCollapsed, config.ThinkingDisplayExpanded}
				cur := na.UI.EffectiveThinkingDisplay()
				next := order[0]
				for i, v := range order {
					if v == cur {
						next = order[(i+1)%len(order)]
						break
					}
				}
				a.cfg.NativeAgent.UI.ThinkingDisplay = next
				a.persistNativeAgentConfig()
				a.openAgentConfigModal(agentTabHarness, "h:thinkUI")
			},
		},
		{
			Label: "UI: Show Tool Args", Detail: onOff(na.UI.EffectiveShowToolArgs()), Path: "h:showArgs",
			Action: func() {
				next := !a.cfg.NativeAgent.UI.EffectiveShowToolArgs()
				a.cfg.NativeAgent.UI.ShowToolArgs = &next
				a.persistNativeAgentConfig()
				a.invalidateACPBlockCaches()
				a.openAgentConfigModal(agentTabHarness, "h:showArgs")
			},
		},
		{
			Label: "UI: Show Timestamps", Detail: onOff(na.UI.EffectiveShowTimestamps()), Path: "h:showTS",
			Action: func() {
				next := !a.cfg.NativeAgent.UI.EffectiveShowTimestamps()
				a.cfg.NativeAgent.UI.ShowTimestamps = &next
				a.persistNativeAgentConfig()
				a.invalidateACPBlockCaches()
				a.openAgentConfigModal(agentTabHarness, "h:showTS")
			},
		},
		{
			Label: "Skills: Compat Dirs", Detail: onOff(!na.Skills.DisableCompatDirs), Path: "h:compatSkills",
			Action: func() {
				a.cfg.NativeAgent.Skills.DisableCompatDirs = !a.cfg.NativeAgent.Skills.DisableCompatDirs
				a.persistNativeAgentConfig()
				a.refreshAgentSkillsCache()
				a.openAgentConfigModal(agentTabHarness, "h:compatSkills")
			},
		},
	}
}

func (a *App) invalidateACPBlockCaches() {
	if a.acp == nil {
		return
	}
	for _, b := range a.acp.blocks {
		b.Rev++
	}
}

// --- Skills Actions ---

func (a *App) toggleSkillDisabled(skillID string) {
	if skillID == "" {
		return
	}
	var next []string
	found := false
	for _, d := range a.cfg.NativeAgent.Skills.Disabled {
		if strings.EqualFold(strings.TrimSpace(d), skillID) {
			found = true
			continue
		}
		next = append(next, d)
	}
	if !found {
		next = append(next, skillID)
		a.notify("Disabled skill: " + skillID)
	} else {
		a.notify("Enabled skill: " + skillID)
	}
	sort.Strings(next)
	a.cfg.NativeAgent.Skills.Disabled = next
	a.persistNativeAgentConfig()
	a.refreshAgentSkillsCache()
	a.openAgentConfigModal(agentTabSkills, skillID)
}

func (a *App) pinSkillToChat(skillID string) {
	if skillID == "" {
		return
	}
	st := a.ensureACP()
	st.pinnedChips = append(st.pinnedChips, acpContextChip{
		Kind:    "skill",
		SkillID: skillID,
		Label:   "skill:" + skillID,
		Pinned:  true,
	})
	a.closeModal(true)
	if !st.open {
		a.openACPPanel()
	} else {
		a.focus = "acpInput"
	}
	a.notify("Attached @skill:" + skillID + " to Agent composer")
	a.invalidate()
}

func (a *App) openSkillFileInEditor(skillID string) {
	for _, sk := range a.agentSkills() {
		if sk.ID == skillID && sk.FilePath != "" {
			a.closeModal(true)
			if err := a.open(sk.FilePath); err != nil {
				a.notify("Could not open SKILL.md: " + err.Error())
			}
			return
		}
	}
}

func (a *App) createNewSkillWizard(workspaceScope bool) {
	if workspaceScope && (a.readOnly || a.isRemote()) {
		if a.readOnly {
			a.notify("Read-Only workspace · trust folder before creating a workspace skill")
			return
		}
	}
	scopeTitle := "Workspace Skill (.sunbook/skills)"
	if !workspaceScope {
		scopeTitle = "User Global Skill"
	}
	a.prompt("New "+scopeTitle+" Name", "", func(name string) {
		name = strings.TrimSpace(name)
		if name == "" {
			a.openAgentConfigModal(agentTabSkills, "")
			return
		}
		a.prompt("Short Description for "+name, "", func(desc string) {
			baseDir := filepath.Join(a.agentSkillsConfigDir(), "skills")
			scope := skills.ScopeUser
			srcLabel := "user:skills"
			if workspaceScope {
				baseDir = filepath.Join(a.root, ".sunbook", "skills")
				scope = skills.ScopeWorkspace
				srcLabel = ".sunbook/skills"
			}
			created, err := skills.CreateTemplate(baseDir, name, desc, scope, srcLabel)
			if err != nil {
				a.notify("Create skill failed: " + err.Error())
				a.openAgentConfigModal(agentTabSkills, "")
				return
			}
			a.refreshAgentSkillsCache()
			a.notify("Created skill " + created.ID)
			a.openAgentConfigModal(agentTabSkills, created.ID)
		})
	})
}

// --- MCP Actions ---

func (a *App) addMCPServerWizard() {
	a.prompt("New MCP Server ID (e.g. filesystem, github, docs)", "", func(id string) {
		id = strings.TrimSpace(id)
		if id == "" || strings.ContainsAny(id, " \t/\\:") {
			a.notify("Invalid MCP server ID")
			a.openAgentConfigModal(agentTabMCP, "")
			return
		}
		if _, exists := a.cfg.NativeAgent.MCPServers[id]; exists {
			a.notify("MCP server " + id + " already exists")
			a.openAgentConfigModal(agentTabMCP, id)
			return
		}
		a.setModal(&modal{
			Title:      "MCP Transport for " + id,
			Compact:    true,
			AutoHeight: true,
			Items: []item{
				{
					Label:  "stdio (Local Command)",
					Detail: "Launch a local MCP server process over stdin/stdout (e.g. npx, uvx, binary)",
					Action: func() {
						a.prompt("Command & Args for "+id+" (e.g. npx -y @modelcontextprotocol/server-filesystem .)", "", func(cmdLine string) {
							fields := strings.Fields(strings.TrimSpace(cmdLine))
							if len(fields) == 0 {
								a.openAgentConfigModal(agentTabMCP, "")
								return
							}
							mcfg := config.MCPServerConfig{
								Transport: "stdio",
								Command:   fields[0],
								Args:      fields[1:],
							}
							if err := config.ValidateMCPServerConfig(id, mcfg); err != nil {
								a.notify(err.Error())
								a.openAgentConfigModal(agentTabMCP, "")
								return
							}
							a.saveAndReconcileMCPServer(id, mcfg)
						})
					},
				},
				{
					Label:  "http (Streamable HTTP / SSE)",
					Detail: "Connect to a remote HTTPS or local HTTP MCP endpoint",
					Action: func() {
						a.prompt("Endpoint URL for "+id, "https://", func(rawURL string) {
							rawURL = strings.TrimSpace(rawURL)
							mcfg := config.MCPServerConfig{
								Transport: "http",
								URL:       rawURL,
							}
							if err := config.ValidateMCPServerConfig(id, mcfg); err != nil {
								a.notify(err.Error())
								a.openAgentConfigModal(agentTabMCP, "")
								return
							}
							a.saveAndReconcileMCPServer(id, mcfg)
						})
					},
				},
			},
			Hint: "Enter selects transport · Esc cancels",
		})
	})
}

func (a *App) saveAndReconcileMCPServer(id string, mcfg config.MCPServerConfig) {
	if a.cfg.NativeAgent.MCPServers == nil {
		a.cfg.NativeAgent.MCPServers = make(map[string]config.MCPServerConfig)
	}
	a.cfg.NativeAgent.MCPServers[id] = mcfg
	a.persistNativeAgentConfig()
	a.reconcileActiveNativeMCPAsync()
	a.notify("Saved MCP server " + id)
	a.openAgentConfigModal(agentTabMCP, id)
}

func (a *App) reconcileActiveNativeMCPAsync() {
	if a.acp == nil || a.acp.nativeSession == nil {
		return
	}
	st := a.acp
	sess := st.nativeSession
	seq := st.connectSeq
	// Create immutable deep snapshots and allocate a monotonic revision on the UI
	// goroutine before handing off to a background goroutine.
	naCfg := config.CloneNativeAgentConfig(a.cfg.NativeAgent)
	secrets := config.CloneAgentMCPSecrets(a.cfg.AgentMCPSecrets)
	rev := sess.AllocateMCPRevision()
	runCtx := st.nativeCtx
	if runCtx == nil {
		runCtx = a.ctx
	}
	go func() {
		notes, applied := sess.ReconcileMCPServersWithRevision(runCtx, rev, naCfg, secrets)
		if !applied {
			return
		}
		statuses := sess.MCPStatus()
		a.post(func() {
			a.withACPSession(st, func() {
				if a.acp == nil || a.acp.connectSeq != seq || rev < a.acp.mcpAppliedRev {
					return
				}
				a.acp.mcpAppliedRev = rev
				a.acp.mcpStatuses = statuses
				for _, n := range notes {
					a.appendACPSystemBlockKind("mcp", n)
				}
				a.invalidate()
			})
		})
	}()
}

func (a *App) editMCPServerMenu(id string) {
	mcfg, ok := a.cfg.NativeAgent.MCPServers[id]
	if !ok {
		a.notify("Workspace MCP servers must be edited in .sunbook/mcp.json or .mcp.json")
		return
	}
	isHTTP := mcfg.EffectiveTransport() == "http"
	var items []item
	if isHTTP {
		items = append(items, item{
			Label:  "Endpoint URL: " + mcfg.URL,
			Detail: "Edit Streamable HTTP endpoint URL",
			Action: func() {
				a.prompt("Endpoint URL for "+id, mcfg.URL, func(val string) {
					next := mcfg
					next.URL = strings.TrimSpace(val)
					if err := config.ValidateMCPServerConfig(id, next); err != nil {
						a.notify(err.Error())
						return
					}
					a.saveAndReconcileMCPServer(id, next)
				})
			},
		})
	} else {
		curCmd := strings.TrimSpace(mcfg.Command + " " + strings.Join(mcfg.Args, " "))
		items = append(items, item{
			Label:  "Command: " + curCmd,
			Detail: "Edit stdio command and arguments",
			Action: func() {
				a.prompt("Command & Args for "+id, curCmd, func(val string) {
					fields := strings.Fields(strings.TrimSpace(val))
					if len(fields) == 0 {
						return
					}
					next := mcfg
					next.Command = fields[0]
					next.Args = fields[1:]
					a.saveAndReconcileMCPServer(id, next)
				})
			},
		})
	}
	items = append(items,
		item{
			Label:  fmt.Sprintf("Timeout: %ds", mcfg.EffectiveTimeoutSec()),
			Detail: "RPC timeout (2–300 seconds)",
			Action: func() {
				a.prompt("MCP Timeout Seconds (2–300)", strconv.Itoa(mcfg.EffectiveTimeoutSec()), func(val string) {
					if n, err := strconv.Atoi(strings.TrimSpace(val)); err == nil && n >= 2 && n <= 300 {
						next := mcfg
						next.TimeoutSec = n
						a.saveAndReconcileMCPServer(id, next)
					} else {
						a.notify("Timeout must be between 2 and 300 seconds")
					}
				})
			},
		},
		item{
			Label:  "Auth Token / Secret Header…",
			Detail: "Save Authorization header or secret env to 0600 .agent-secrets.json",
			Action: func() { a.editMCPServerSecret(id) },
		},
		item{
			Label:  "Back to MCP Tab",
			Detail: "Return without further changes",
			Action: func() { a.openAgentConfigModal(agentTabMCP, id) },
		},
	)
	a.setModal(&modal{
		Title:      "Edit MCP Server · " + id,
		Compact:    true,
		AutoHeight: true,
		Items:      items,
		Hint:       "Enter edits · Esc back",
	})
}

func (a *App) toggleMCPServerDisabled(id string) {
	mcfg, ok := a.cfg.NativeAgent.MCPServers[id]
	if !ok {
		a.notify("Workspace MCP servers are controlled via .sunbook/mcp.json or .mcp.json")
		return
	}
	mcfg.Disabled = !mcfg.Disabled
	a.saveAndReconcileMCPServer(id, mcfg)
}

func (a *App) editMCPServerSecret(id string) {
	var target *tools.MCPServerStatus
	for _, st := range a.agentMCPStatuses() {
		if st.ID == id {
			cp := st
			target = &cp
			break
		}
	}
	if target == nil {
		return
	}
	targetEntry := target.DiscoveredEntry()
	tr := target.Config.EffectiveTransport()
	secretKey := "Authorization"
	sub := fmt.Sprintf("Bound to %s (%s) in 0600 .agent-secrets.json · Ctrl+D clears", targetEntry.EffectiveSource(), tr)
	placeholder := "Bearer <token> (leave blank to keep current)"
	if tr == "stdio" {
		secretKey = "MCP_API_TOKEN"
		sub = fmt.Sprintf("Bound to %s (stdio env MCP_API_TOKEN) in 0600 .agent-secrets.json · Ctrl+D clears", targetEntry.EffectiveSource())
		placeholder = "Secret token value…"
	}
	a.setModal(&modal{
		Title:        "MCP Secret · " + id,
		Subtitle:     sub,
		InputEnabled: true,
		Secret:       true,
		Compact:      true,
		Placeholder:  placeholder,
		ClearSecret: func() {
			if a.cfg.AgentMCPSecrets != nil {
				config.DeleteBoundMCPSecret(a.cfg.AgentMCPSecrets, targetEntry)
				if a.cfg.FilePath != "" {
					_ = config.SaveAgentMCPSecrets(a.cfg.FilePath, a.cfg.AgentMCPSecrets)
				}
			}
			a.reconcileActiveNativeMCPAsync()
			a.notify("Cleared MCP secrets for " + id)
			a.openAgentConfigModal(agentTabMCP, id)
		},
		Submit: func(val string, _ int) {
			val = strings.TrimSpace(val)
			if val != "" {
				a.cfg.AgentMCPSecrets = config.SetBoundMCPSecret(a.cfg.AgentMCPSecrets, targetEntry, secretKey, val)
				if a.cfg.FilePath != "" {
					if err := config.SaveAgentMCPSecrets(a.cfg.FilePath, a.cfg.AgentMCPSecrets); err != nil {
						a.notify("Failed saving MCP secret: " + err.Error())
						return
					}
				}
				a.reconcileActiveNativeMCPAsync()
				a.notify("Saved bound MCP secret for " + id + " (0600)")
			}
			a.openAgentConfigModal(agentTabMCP, id)
		},
	})
}

func (a *App) testOrReconnectMCPServer(id string) {
	if a.readOnly {
		a.notify("Read-Only workspace · trust folder before connecting MCP servers")
		return
	}
	var target *tools.MCPServerStatus
	for _, st := range a.agentMCPStatuses() {
		if st.ID == id {
			cp := st
			target = &cp
			break
		}
	}
	if target == nil {
		return
	}
	// If native session is active, reconnect live; otherwise run standalone TestMCPServer check.
	if a.acp != nil && a.acp.nativeSession != nil && !target.Config.Disabled {
		sess := a.acp.nativeSession
		seq := a.acp.connectSeq
		a.notify("Reconnecting MCP server " + id + "…")
		go func() {
			ctx, cancel := context.WithTimeout(a.ctx, 20*time.Second)
			defer cancel()
			note, err := sess.ReconnectMCPServer(ctx, id)
			statuses := sess.MCPStatus()
			a.post(func() {
				if a.acp != nil && a.acp.connectSeq == seq {
					a.acp.mcpStatuses = statuses
				}
				if err != nil {
					a.notify("MCP " + id + " failed: " + err.Error())
				} else {
					a.notify(note)
				}
				if modalKindOf(a.modal) == modalKindAgentConfig {
					a.openAgentConfigModal(agentTabMCP, id)
				} else {
					a.invalidate()
				}
			})
		}()
		return
	}

	secrets, _ := config.ResolveBoundMCPSecrets(target.DiscoveredEntry(), a.cfg.AgentMCPSecrets)
	secretEnvs := agent.ProviderSecretEnvNames(a.cfg.NativeAgent)
	cfgCopy := config.CloneMCPServerConfig(target.Config)
	a.notify("Testing MCP server " + id + "…")
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, 20*time.Second)
		defer cancel()
		res := tools.TestMCPServer(ctx, id, cfgCopy, secrets, secretEnvs)
		a.post(func() {
			a.message = ""
			if res.Err != nil {
				body := fmt.Sprintf("Server: %s (%s)\nElapsed: %s\n\nError:\n%s", id, cfgCopy.EffectiveTransport(), res.Elapsed.Round(time.Millisecond), res.Err.Error())
				if res.StderrTail != "" {
					body += "\n\nStderr:\n" + res.StderrTail
				}
				a.showText("MCP Connection Test Failed", body)
				return
			}
			var sb strings.Builder
			fmt.Fprintf(&sb, "Server:    %s (%s %s)\nTransport: %s\nElapsed:   %s\nTools:     %d\nResources: %d\nPrompts:   %d\n",
				id, res.ServerInfo.Name, res.ServerInfo.Version, cfgCopy.EffectiveTransport(), res.Elapsed.Round(time.Millisecond),
				len(res.Tools), len(res.Resources), len(res.Prompts))
			if len(res.Tools) > 0 {
				sb.WriteString("\nDiscovered Tools:\n")
				for _, t := range res.Tools {
					fmt.Fprintf(&sb, "  - %s: %s\n", t.Name, t.Description)
				}
			}
			if len(res.Resources) > 0 {
				sb.WriteString("\nDiscovered Resources:\n")
				for _, r := range res.Resources {
					fmt.Fprintf(&sb, "  - %s (%s)\n", r.URI, r.Name)
				}
			}
			if len(res.Prompts) > 0 {
				sb.WriteString("\nDiscovered Prompts:\n")
				for _, p := range res.Prompts {
					fmt.Fprintf(&sb, "  - %s: %s\n", p.Name, p.Description)
				}
			}
			a.showText("MCP Connection Test Passed", sb.String())
		})
	}()
}

func (a *App) showMCPServerLogs(id string) {
	for _, st := range a.agentMCPStatuses() {
		if st.ID == id {
			if strings.TrimSpace(st.StderrTail) == "" {
				a.notify("No stderr output captured for MCP server " + id)
				return
			}
			a.showText("MCP Stderr Logs · "+id, st.StderrTail)
			return
		}
	}
}

func (a *App) removeMCPServer(id string) {
	mcfg, ok := a.cfg.NativeAgent.MCPServers[id]
	if !ok {
		a.notify("Workspace MCP servers must be removed from .sunbook/mcp.json or .mcp.json")
		return
	}
	delete(a.cfg.NativeAgent.MCPServers, id)
	a.persistNativeAgentConfig()
	if a.cfg.AgentMCPSecrets != nil {
		config.DeleteBoundMCPSecret(a.cfg.AgentMCPSecrets, config.DiscoveredMCPServer{
			ID:     id,
			Source: "global",
			Config: mcfg,
		})
		if a.cfg.FilePath != "" {
			_ = config.SaveAgentMCPSecrets(a.cfg.FilePath, a.cfg.AgentMCPSecrets)
		}
	}
	a.reconcileActiveNativeMCPAsync()
	a.notify("Removed MCP server " + id)
	a.openAgentConfigModal(agentTabMCP, "")
}

// --- External ACP & Hooks Actions ---

func (a *App) addExternalACPAgentWizard() {
	a.prompt("External ACP Agent ID (e.g. my-agent)", "", func(id string) {
		id = strings.TrimSpace(id)
		if id == "" || strings.ContainsAny(id, " \t/\\") {
			a.notify("Invalid agent ID")
			a.openAgentConfigModal(agentTabACP, "")
			return
		}
		a.prompt("Command & Args for "+id, "", func(cmdLine string) {
			fields := strings.Fields(strings.TrimSpace(cmdLine))
			if len(fields) == 0 {
				a.openAgentConfigModal(agentTabACP, "")
				return
			}
			if a.cfg.Agents == nil {
				a.cfg.Agents = config.DefaultAgents()
			}
			a.cfg.Agents[id] = config.AgentConfig{
				Name:    id + " (ACP)",
				Command: fields[0],
				Args:    fields[1:],
			}
			a.persistExternalAgentsConfig()
			a.notify("Added ACP agent " + id)
			a.openAgentConfigModal(agentTabACP, "acp:"+id)
		})
	})
}

func (a *App) editExternalACPAgentCommand(id string) {
	if a.cfg.Agents == nil {
		a.cfg.Agents = config.DefaultAgents()
	}
	ag, ok := a.cfg.Agents[id]
	if !ok {
		return
	}
	cur := strings.TrimSpace(ag.Command + " " + strings.Join(ag.Args, " "))
	a.prompt("Command & Args for "+ag.EffectiveName(id), cur, func(val string) {
		fields := strings.Fields(strings.TrimSpace(val))
		if len(fields) == 0 {
			a.openAgentConfigModal(agentTabACP, "acp:"+id)
			return
		}
		ag.Command = fields[0]
		ag.Args = fields[1:]
		a.cfg.Agents[id] = ag
		a.persistExternalAgentsConfig()
		a.openAgentConfigModal(agentTabACP, "acp:"+id)
	})
}

func (a *App) toggleExternalACPAgent(id string) {
	if a.cfg.Agents == nil {
		a.cfg.Agents = config.DefaultAgents()
	}
	ag, ok := a.cfg.Agents[id]
	if !ok {
		return
	}
	ag.Disabled = !ag.Disabled
	a.cfg.Agents[id] = ag
	a.persistExternalAgentsConfig()
	a.openAgentConfigModal(agentTabACP, "acp:"+id)
}

func (a *App) persistExternalAgentsConfig() {
	if a.cfg.FilePath == "" {
		return
	}
	if err := config.SaveAgents(a.cfg.FilePath, a.cfg.Agents); err != nil {
		a.notify("Save agents failed: " + err.Error())
	} else {
		a.notifyConfigChanged()
	}
}

func (a *App) addNativeHookWizard() {
	events := []string{"PreToolUse", "PostToolUse", "PostEdit", "Stop"}
	var items []item
	for _, ev := range events {
		ev := ev
		items = append(items, item{
			Label:  ev,
			Detail: "Trigger command on " + ev,
			Action: func() {
				a.prompt("Match Tool Name (* for all)", "*", func(matchTool string) {
					matchTool = strings.TrimSpace(matchTool)
					a.prompt("Hook Command & Args", "", func(cmdLine string) {
						fields := strings.Fields(strings.TrimSpace(cmdLine))
						if len(fields) == 0 {
							a.openAgentConfigModal(agentTabACP, "")
							return
						}
						a.cfg.NativeAgent.Hooks = append(a.cfg.NativeAgent.Hooks, config.AgentHookConfig{
							Event:     ev,
							MatchTool: matchTool,
							Command:   fields[0],
							Args:      fields[1:],
						})
						a.persistNativeAgentConfig()
						idx := len(a.cfg.NativeAgent.Hooks) - 1
						a.notify("Added " + ev + " hook")
						a.openAgentConfigModal(agentTabACP, fmt.Sprintf("hook:%d", idx))
					})
				})
			},
		})
	}
	a.setModal(&modal{
		Title:      "Select Lifecycle Hook Event",
		Compact:    true,
		AutoHeight: true,
		Items:      items,
		Hint:       "Enter selects event · Esc cancels",
	})
}

func (a *App) toggleNativeHook(idx int) {
	if idx < 0 || idx >= len(a.cfg.NativeAgent.Hooks) {
		return
	}
	a.cfg.NativeAgent.Hooks[idx].Disabled = !a.cfg.NativeAgent.Hooks[idx].Disabled
	a.persistNativeAgentConfig()
	a.openAgentConfigModal(agentTabACP, fmt.Sprintf("hook:%d", idx))
}

func (a *App) removeNativeHook(idx int) {
	if idx < 0 || idx >= len(a.cfg.NativeAgent.Hooks) {
		return
	}
	a.cfg.NativeAgent.Hooks = append(a.cfg.NativeAgent.Hooks[:idx], a.cfg.NativeAgent.Hooks[idx+1:]...)
	a.persistNativeAgentConfig()
	a.notify("Removed lifecycle hook")
	a.openAgentConfigModal(agentTabACP, "")
}

func onOff(v bool) string {
	if v {
		return "On"
	}
	return "Off"
}

func nonEmpty(s, fallback string) string {
	if strings.TrimSpace(s) != "" {
		return s
	}
	return fallback
}
